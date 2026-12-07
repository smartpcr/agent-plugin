//go:build scenario

package scenarios

import (
	"strings"
	"testing"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui ui.Req is the request type the product renderer and message catalogue take; the expected text is computed from it
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/msg msg.ToolcardAllowedByGrant and msg.ToolcardReturnedLater are the catalogue keys the oracle fixtures expect
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// goodUIConv4 is a before-restart report that meets steps 2 to 5 of
// DH-E-UICONV-4 for dir.
func goodUIConv4(dir string) uiconv4Report {
	return uiconv4Report{
		SecondAnswerSettledBy: "owner, another tab", GrantLabel: "write under " + dir,
		StripA: []string{dir}, StripB: []string{dir},
		ThirdOutcome: "allowed-by-grant", ThirdDecision: "finished · " + ui.Req{Lang: "en"}.T(msg.ToolcardAllowedByGrant),
		FourthPrompt: true,
	}
}

// The DH-E-UICONV-4 oracle accepts a third write that ran on the session grant
// and refuses one that was denied, allowed once, prompted, or says a decision
// other than "allowed by session grant".
func TestUIConv4ThirdWriteMustBeAllowedByTheGrant(t *testing.T) {
	const dir = "/tmp/outside"
	if miss := uiconv4Before(goodUIConv4(dir), dir); len(miss) != 0 {
		t.Fatalf("a compliant report fails: %q", miss)
	}
	for name, spoil := range map[string]func(*uiconv4Report){
		"denied":        func(r *uiconv4Report) { r.ThirdOutcome, r.ThirdDecision = "rejected", "denied" },
		"allowed once":  func(r *uiconv4Report) { r.ThirdOutcome, r.ThirdDecision = "allowed-once", "allowed once" },
		"text only":     func(r *uiconv4Report) { r.ThirdOutcome = "" },
		"outcome only":  func(r *uiconv4Report) { r.ThirdDecision = "denied" },
		"prompted":      func(r *uiconv4Report) { r.ThirdPrompted = true },
		"no who":        func(r *uiconv4Report) { r.SecondAnswerSettledBy = "" },
		"strip kept":    func(r *uiconv4Report) { r.RevokedStripB = []string{dir} },
		"label no path": func(r *uiconv4Report) { r.GrantLabel = "write here" },
	} {
		r := goodUIConv4(dir)
		spoil(&r)
		if len(uiconv4Before(r, dir)) == 0 {
			t.Errorf("%s: the oracle accepts %+v", name, r)
		}
	}
}

// goodUIConv5 is a report that meets DH-E-UICONV-5's Then for an edit of
// uiconv5Original that replaced beta with BETA and added epsilon.
func goodUIConv5() (r uiconv5Report, after string) {
	after = "alpha\nBETA\ngamma\ndelta\nepsilon\n"
	cards := []uiconv5Card{
		{Call: "c1", Kind: "command", State: "failed", Text: "100% exit 2", Colours: true},
		{Call: "c2", Kind: "edit", State: "finished", Text: "+2 -1\n-beta\n+BETA\n+epsilon", Added: 2, Removed: 1},
		{Call: "c3", Kind: "script", State: "finished"},
		{Call: "c4", Kind: "nested", State: "finished", Parent: "c3"},
		{Call: "c5", Kind: "hung", State: "outcome-unknown", Late: "ok", Text: ui.Req{Lang: "en"}.T(msg.ToolcardReturnedLater)},
	}
	detached := append([]uiconv5Card(nil), cards...)
	detached[4].Late, detached[4].Text = "", ""
	return uiconv5Report{Detached: detached, Returned: cards, Reloaded: append([]uiconv5Card(nil), cards...)}, after
}

// The DH-E-UICONV-5 oracle checks the edit card against the file's own diff:
// signs alone, wrong counts or a missing changed line fail, and so does a hung
// card that does not say how it returned.
func TestUIConv5EditCardMustShowTheFilesDiff(t *testing.T) {
	r, after := goodUIConv5()
	if miss := untruthful(r, uiconv5Original, after); len(miss) != 0 {
		t.Fatalf("a compliant report fails: %q", miss)
	}
	for name, spoil := range map[string]func(*uiconv5Card){
		"signs only":   func(c *uiconv5Card) { c.Text, c.Added, c.Removed = "+ -", 0, 0 },
		"wrong counts": func(c *uiconv5Card) { c.Added = 3 },
		"line missing": func(c *uiconv5Card) { c.Text = strings.Replace(c.Text, "+epsilon", "", 1) },
	} {
		r, after := goodUIConv5()
		spoil(&r.Returned[1])
		r.Reloaded[1] = r.Returned[1]
		if len(untruthful(r, uiconv5Original, after)) == 0 {
			t.Errorf("%s: the oracle accepts %+v", name, r.Returned[1])
		}
	}
	if miss := untruthful(r, uiconv5Original, uiconv5Original); len(miss) == 0 {
		t.Error("the oracle accepts a turn that did not edit the file")
	}
	r, after = goodUIConv5()
	r.Returned[4].Late, r.Reloaded[4].Late = "", ""
	if len(untruthful(r, uiconv5Original, after)) == 0 {
		t.Error("the oracle accepts a hung card with no late return")
	}
}

// lineDiff counts lines by their longest common subsequence: a replaced line is
// one removed and one added, unchanged lines are neither.
func TestLineDiffCountsChangedLines(t *testing.T) {
	added, removed := lineDiff("a\nb\nc\n", "a\nB\nc\nd\n")
	if strings.Join(added, ",") != "B,d" || strings.Join(removed, ",") != "b" {
		t.Errorf("added %q removed %q", added, removed)
	}
	if added, removed := lineDiff("a\n", "a\n"); len(added)+len(removed) != 0 {
		t.Errorf("an unchanged file has a diff: %q %q", added, removed)
	}
}

// The English text the DH-E-UICONV-4 and -5 oracles state is the catalogue's.
func TestUIConvStatedTextIsTheCatalogue(t *testing.T) {
	en := ui.Req{Lang: "en"}
	for _, c := range []struct {
		stated string
		key    msg.Key
	}{
		{uiconv4ByGrant, msg.ToolcardAllowedByGrant},
		{lateText("ok"), msg.ToolcardReturnedLater},
		{lateText("failed"), msg.ToolcardReturnedFailed},
	} {
		if want := en.T(c.key); c.stated != want {
			t.Errorf("%s: the oracle states %q, the catalogue says %q", c.key, c.stated, want)
		}
	}
}

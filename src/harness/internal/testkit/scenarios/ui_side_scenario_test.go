//go:build scenario

package scenarios

import (
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// sideWeb starts the built dsh web host on s.Home and returns its launch link;
// the host is stopped by the scenario's cleanup, or by the returned stop first.
func sideWeb(t *testing.T, s *scenario.S) (link string, stop func()) {
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + s.Home}, s.Bin, "--home", s.Home, "web")
	done := false
	stop = func() {
		if !done {
			done = true
			_ = terminate(t, h)
			h.await(time.Minute)
		}
	}
	s.Cleanup(stop)
	return h.waitFor(t, 2*time.Minute, "a launch link", func(out string) string { return launchLink.FindString(plainText(out)) }), stop
}

// TestTwoTabsAndAProcessKeepOneSessionList is the DH-E-UISIDE-1 scenario
// (docs/harness/areas/ui-sidebar-workspace.md): two browser tabs and a second
// process keep one session list, across a host restart.
//
// Given the built dsh web host on a scratch home, When the operator's pinned
// Chrome drives tabs A and B through steps (1)-(6) (DSH_SCENARIO_UISIDE1_LIVE:
// create and prompt, hidden end of turn, show, mark/rename/pin/move in B,
// archive a running session with cancel, stop-and-archive and undo, a second
// `{bin} --home {home}` process creating a third session), the host is stopped
// and started again (7), and the driver deletes a session in B and opens the
// panel wide and narrow (DSH_SCENARIO_UISIDE1_AFTER, (8)-(9)),
// Then every observation the area names holds, the states saved before the
// restart read the same after it, and the deleted session answers not found.
// Cleanup: the host is stopped; scenario.Run removes the home and the operator
// command its browser profile.
//
// Inputs: DSH_SCENARIO_UISIDE1_LIVE over {link}, {origin}, {bin}, {home}, {out},
// writing {"keyboard":true,"runningInB":true,"unreadHidden":true,"acked":false,
// "clearedOnShow":true,"changesInA":true,"failedMark":true,"archiveNamedTurn":true,
// "undoCancelled":true,"thirdInBoth":true,"state":{"<session>":"<pin,unread,order>"}};
// DSH_SCENARIO_UISIDE1_AFTER over {link}, {origin}, {out}, writing
// {"state":{...},"deleted":"<session>","deletedGoneInA":true,"deletedStatus":404,"docked":true,
// "overlayEscape":true}.
//
//dsh:scenario DH-E-UISIDE-1
func TestTwoTabsAndAProcessKeepOneSessionList(t *testing.T) {
	scenario.Run(t, "DH-E-UISIDE-1", scenario.Needs{
		Bin: true, Deadline: 30 * time.Minute,
		Env: []string{"DSH_SCENARIO_UISIDE1_LIVE", "DSH_SCENARIO_UISIDE1_AFTER"},
	}, func(s *scenario.S) {
		link, stop := sideWeb(t, s)
		var live struct {
			Keyboard, RunningInB, UnreadHidden, Acked, ClearedOnShow, ChangesInA,
			FailedMark, ArchiveNamedTurn, UndoCancelled, ThirdInBoth bool
			State map[string]string `json:"state"`
		}
		operatorJSON(t, "DSH_SCENARIO_UISIDE1_LIVE", "drives tabs A and B and a second process",
			map[string]string{"link": link, "origin": originOf(link), "bin": s.Bin, "home": s.Home}, &live)
		for name, ok := range map[string]bool{
			"keyboard moves through the list": live.Keyboard, "B shows the new row running": live.RunningInB,
			"both tabs show unread while A is hidden": live.UnreadHidden, "the mark clears in both on show": live.ClearedOnShow,
			"B's changes appear in A": live.ChangesInA, "the failed session has the failure mark": live.FailedMark,
			"the archive dialog names the running turn": live.ArchiveNamedTurn, "undo lists it, turn cancelled by the user": live.UndoCancelled,
			"the second process's session is in both tabs": live.ThirdInBoth,
		} {
			if !ok {
				t.Errorf("before the restart: %s does not hold", name)
			}
		}
		if live.Acked {
			t.Error("an acknowledgement was sent while A was hidden")
		}
		if len(live.State) == 0 {
			t.Fatal("DSH_SCENARIO_UISIDE1_LIVE reported no session state")
		}

		stop()
		link, _ = sideWeb(t, s)
		var after struct {
			State          map[string]string `json:"state"`
			Deleted        string            `json:"deleted"`
			DeletedGoneInA bool              `json:"deletedGoneInA"`
			DeletedStatus  int               `json:"deletedStatus"`
			Docked         bool              `json:"docked"`
			OverlayEscape  bool              `json:"overlayEscape"`
		}
		operatorJSON(t, "DSH_SCENARIO_UISIDE1_AFTER", "deletes in B and opens the panel wide and narrow",
			map[string]string{"link": link, "origin": originOf(link)}, &after)
		for id, st := range live.State {
			if got := after.State[id]; id != after.Deleted && got != st {
				t.Errorf("session %s after the restart is %q, was %q", id, got, st)
			}
		}
		if _, kept := live.State[after.Deleted]; !kept || !after.DeletedGoneInA || after.DeletedStatus != 404 {
			t.Errorf("the deleted session: gone in A %v, its URL answered %d, want gone and 404", after.DeletedGoneInA, after.DeletedStatus)
		}
		if !after.Docked || !after.OverlayEscape {
			t.Errorf("the panel: docked when wide %v, an overlay Escape closes when narrow %v", after.Docked, after.OverlayEscape)
		}
	})
}

// TestContextMenuAndShortcuts is the DH-E-UIKIT-4 scenario
// (docs/harness/areas/ui-kit.md): a context menu shows what is allowed, a stale
// item says so, and a shortcut can be looked up and changed.
//
// Given the built dsh web host on a scratch home, When the operator's pinned
// Chrome right-clicks a session row, presses Shift+F10 on it, right-clicks in a
// text field, deletes the session from another tab and uses an item of the menu
// left open, then opens the shortcut help, searches by a key, records a clashing
// and a free chord, reloads and restores the default (DSH_SCENARIO_UIKIT4_UI),
// Then the menu appears within the timeout with the fast items and a row naming
// the omitted contribution, the keyboard opening is at the row, the text field
// keeps the browser's menu, the stale item reports the session gone and changes
// nothing, the clash is refused beside its row, and the free chord and the
// restored default work after a reload and in a second tab.
// Cleanup: the operator command clears the stored bindings; the host is stopped
// and the home removed.
//
// Input: DSH_SCENARIO_UIKIT4_UI over {link}, {origin}, {out}, writing
// {"items":["..."],"omitted":"<contribution>","withinTimeout":true,
// "keyboardAtRow":true,"nativeInField":true,"staleReported":true,
// "staleChanged":false,"clashRefused":true,"freeAfterReload":true,
// "freeInSecondTab":true,"defaultRestored":true}.
//
//dsh:scenario DH-E-UIKIT-4
func TestContextMenuAndShortcuts(t *testing.T) {
	scenario.Run(t, "DH-E-UIKIT-4", scenario.Needs{
		Bin: true, Deadline: 20 * time.Minute, Env: []string{"DSH_SCENARIO_UIKIT4_UI"},
	}, func(s *scenario.S) {
		link, _ := sideWeb(t, s)
		var got struct {
			Items                                             []string `json:"items"`
			Omitted                                           string   `json:"omitted"`
			WithinTimeout, KeyboardAtRow, NativeInField       bool
			StaleReported, StaleChanged, ClashRefused         bool
			FreeAfterReload, FreeInSecondTab, DefaultRestored bool
		}
		operatorJSON(t, "DSH_SCENARIO_UIKIT4_UI", "drives the context menu and the shortcut help",
			map[string]string{"link": link, "origin": originOf(link)}, &got)
		if !got.WithinTimeout || len(got.Items) == 0 || got.Omitted == "" || slices.Contains(got.Items, got.Omitted) {
			t.Errorf("the menu: within the timeout %v, items %q, omitted row %q", got.WithinTimeout, got.Items, got.Omitted)
		}
		if !got.KeyboardAtRow || !got.NativeInField {
			t.Errorf("Shift+F10 at the row %v; the text field keeps the browser menu %v", got.KeyboardAtRow, got.NativeInField)
		}
		if !got.StaleReported || got.StaleChanged {
			t.Errorf("the stale item: reported %v, changed something %v", got.StaleReported, got.StaleChanged)
		}
		if !got.ClashRefused || !got.FreeAfterReload || !got.FreeInSecondTab || !got.DefaultRestored {
			t.Errorf("shortcuts: clash refused %v, free chord after reload %v and in a second tab %v, default restored %v",
				got.ClashRefused, got.FreeAfterReload, got.FreeInSecondTab, got.DefaultRestored)
		}
	})
}

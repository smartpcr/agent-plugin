//go:build scenario

package scenarios

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// uicore4Files writes the scenario's files into dir: a 200 MiB file, a text
// file, a valid PNG and a PNG that does not decode.
func uicore4Files(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	write := func(key, name string, data []byte) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		files[key] = p
	}
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(1, 1, color.RGBA{R: 200, A: 255})
	var good bytes.Buffer
	if err := png.Encode(&good, img); err != nil {
		t.Fatal(err)
	}
	write("text", "notes-uicore4.txt", []byte("uicore4 notes\n"))
	write("good", "good-uicore4.png", good.Bytes())
	write("bad", "bad-uicore4.png", append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0xff}, 64)...))
	write("big", "big-uicore4.bin", nil)
	if err := os.Truncate(files["big"], 200<<20); err != nil {
		t.Fatal(err)
	}
	return files
}

// TestChineseUIAndUploads is the DH-E-UICORE-4 scenario
// (docs/harness/areas/ui-core.md; DH-D-UICORE-7/-8; authored and run in
// DH-S-48, 48.5).
//
// Given the candidate's web profile on loopback, a home, a replayed session,
// the pinned Chromium signed in as the owner, a 200 MiB file, a text file, a
// valid and an undecodable image, and a second profile preferring Chinese,
// When (1) the second profile opens the UI, (2) the first switches to Chinese,
// (3) the large file is picked, cancelled half-way and retried, the text file
// dropped and the images pasted, (4) the page reloads, (5) the host restarts
// and the message is sent,
// Then (1) the page is Chinese with lang set; (2) every visible string, the
// island labels and the next streamed fragment are Chinese, file names and
// model output unchanged; (3) progress shows the total and advances, cancel
// stops the request, the retry completes, the bad image is refused and the
// others become chips; (4, 5) the chips stay and the stored message names the
// three files.
// Cleanup: the host stops; the home and files by scenario.Run; the driver
// removes its profiles.
//
// Inputs: DSH_BROWSER; DSH_SCENARIO_UICORE4_SEED over {origin} and {out}
// writing {"session":""}; DSH_SCENARIO_UICORE4_UI over {step}
// (second-profile|switch|files|reload|send), {origin}, {session}, {big},
// {text}, {good}, {bad} and {out} writing {"lang":"","untranslated":[],
// "fragmentLang":"","namesKept":false,"total":0,"advanced":false,
// "cancelled":false,"retried":false,"refused":[],"chips":[]}.
//
//dsh:scenario DH-E-UICORE-4
func TestChineseUIAndUploads(t *testing.T) {
	scenario.Run(t, "DH-E-UICORE-4", scenario.Needs{Bin: true, Deadline: 30 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_UICORE4_SEED", "DSH_SCENARIO_UICORE4_UI"}}, func(s *scenario.S) {
		files := uicore4Files(t, s.TempDir())
		r := startRC(t, s, s.Home, s19NoOpen)
		var seeded struct{ Session string }
		operatorJSON(t, "DSH_SCENARIO_UICORE4_SEED", "replays a session", map[string]string{"origin": r.origin}, &seeded)
		type report struct {
			Lang, FragmentLang                      string
			Untranslated, Refused, Chips            []string
			NamesKept, Advanced, Cancelled, Retried bool
			Total                                   int64
		}
		step := func(name string) report {
			t.Helper()
			vars := map[string]string{"origin": r.origin, "session": seeded.Session}
			for k, p := range files {
				vars[k] = p
			}
			var x report
			rcDrive(t, s, "DSH_SCENARIO_UICORE4_UI", name, vars, &x)
			return x
		}
		chips := []string{filepath.Base(files["big"]), filepath.Base(files["text"]), filepath.Base(files["good"])}
		hasChips := func(got []string) bool {
			return len(got) == len(chips) && !slices.ContainsFunc(chips, func(c string) bool { return !slices.Contains(got, c) })
		}
		if x := step("second-profile"); !strings.HasPrefix(x.Lang, "zh") {
			t.Errorf("(1) the second profile's page has lang %q, want Chinese", x.Lang)
		}
		if x := step("switch"); !strings.HasPrefix(x.Lang, "zh") || !strings.HasPrefix(x.FragmentLang, "zh") || len(x.Untranslated) > 0 || !x.NamesKept {
			t.Errorf("(2) after the switch: %+v", x)
		}
		if x := step("files"); x.Total != 200<<20 || !x.Advanced || !x.Cancelled || !x.Retried ||
			!slices.Equal(x.Refused, []string{filepath.Base(files["bad"])}) || !hasChips(x.Chips) {
			t.Errorf("(3) the uploads: %+v, want total %d, chips %q, bad image refused", x, 200<<20, chips)
		}
		if x := step("reload"); !hasChips(x.Chips) {
			t.Errorf("(4) after the reload the chips are %q, want %q", x.Chips, chips)
		}
		_ = terminate(t, r.h)
		r.h.await(time.Minute)
		r = startRC(t, s, s.Home, s19NoOpen)
		if x := step("send"); !hasChips(x.Chips) {
			t.Errorf("(5) after the restart the chips are %q, want %q", x.Chips, chips)
		}
		stored, err := json.Marshal(storedHistory(t, s, s.Home, seeded.Session))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range chips {
			if !strings.Contains(string(stored), c) {
				t.Errorf("(5) the sent message does not refer to the stored file %s", c)
			}
		}
	})
}

// TestPanesResizeTabsMove is the DH-E-UIKIT-3 scenario
// (docs/harness/areas/ui-kit.md; DH-D-UIKIT-5/-6; authored and run in DH-S-48,
// 48.5).
//
// Given the candidate, a session with a real terminal running a counter and a
// file preview in the side panel, the pinned Chromium at 1600, 1100, 900 and
// 600 px, with a touch-emulation pass,
// When each divider is dragged and keyed, the page reloads, the panel splits,
// the terminal tab moves to the other pane and back by menu and by key, a tab
// moves to a second tab of the session, the widths are stepped through, and
// one move repeats with the dock module blocked,
// Then the centre is never under 400 px; widths survive the reload; the
// terminal socket never closes and its counter never restarts; the second
// tab's change shows in the first; at 1600 and 1100 the panel is docked beside
// a transcript of at least 400 px, at 900 and 600 an overlay; at 600 the
// navigation is a page and the panel covers the centre; with the module
// blocked the move happens through a page load.
// Cleanup: the driver closes the terminal and deletes the session; the host
// stops; the home by scenario.Run.
//
// Inputs: DSH_BROWSER; DSH_SCENARIO_UIKIT3_SEED over {origin} and {out}
// writing {"session":""}; DSH_SCENARIO_UIKIT3_UI over {step} (pointer|touch),
// {origin}, {session} and {out} writing {"minCentre":0,"widthsKept":false,
// "socketCloses":0,"counterRestarts":0,"crossTab":false,"panel":{"1600":
// "docked"},"transcript":{"1600":0},"navPage":false,"panelCovers":false,
// "blockedMove":false}.
//
//dsh:scenario DH-E-UIKIT-3
func TestPanesResizeTabsMove(t *testing.T) {
	scenario.Run(t, "DH-E-UIKIT-3", scenario.Needs{Bin: true, Deadline: 30 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_UIKIT3_SEED", "DSH_SCENARIO_UIKIT3_UI"}}, func(s *scenario.S) {
		r := startRC(t, s, s.Home, s19NoOpen)
		var seeded struct{ Session string }
		operatorJSON(t, "DSH_SCENARIO_UIKIT3_SEED", "replays the terminal session", map[string]string{"origin": r.origin}, &seeded)
		for _, pass := range []string{"pointer", "touch"} {
			var x struct {
				MinCentre, SocketCloses, CounterRestarts                int
				WidthsKept, CrossTab, NavPage, PanelCovers, BlockedMove bool
				Panel                                                   map[string]string
				Transcript                                              map[string]int
			}
			rcDrive(t, s, "DSH_SCENARIO_UIKIT3_UI", pass, map[string]string{"origin": r.origin, "session": seeded.Session}, &x)
			if x.MinCentre < 400 || !x.WidthsKept || x.SocketCloses != 0 || x.CounterRestarts != 0 || !x.CrossTab || !x.BlockedMove {
				t.Errorf("%s: centre min %d px, widths kept %v, socket closes %d, counter restarts %d, cross-tab %v, blocked move %v",
					pass, x.MinCentre, x.WidthsKept, x.SocketCloses, x.CounterRestarts, x.CrossTab, x.BlockedMove)
			}
			for w, want := range map[string]string{"1600": "docked", "1100": "docked", "900": "overlay", "600": "overlay"} {
				if x.Panel[w] != want || want == "docked" && x.Transcript[w] < 400 {
					t.Errorf("%s at %s px: the panel is %q beside a %d px transcript, want %s", pass, w, x.Panel[w], x.Transcript[w], want)
				}
			}
			if !x.NavPage || !x.PanelCovers {
				t.Errorf("%s at 600 px: navigation a page %v, panel covers the centre %v", pass, x.NavPage, x.PanelCovers)
			}
		}
	})
}

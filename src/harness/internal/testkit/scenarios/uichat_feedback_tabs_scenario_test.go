//go:build scenario

package scenarios

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// uichat6Viewer is what the operator's driver reports of the image viewer.
type uichat6Viewer struct {
	FocusStayed  bool   `json:"focusStayed"`  // Tab never left the open dialog
	ActualSize   bool   `json:"actualSize"`   // after the switch the image was drawn at its natural width and height
	ClipboardPNG bool   `json:"clipboardPNG"` // the clipboard held a PNG after copy
	Chip         bool   `json:"chip"`         // the composer gained a chip for the image
	Uploads      int    `json:"uploads"`      // the requests the drop sent
	Desktop      string `json:"desktop"`      // the dragged-out file, or "unsupported"
}

// TestFeedbackFromTwoTabsAndAFileOutOfThePage is DH-E-UICHAT-6 (Stage 11.2,
// step 58.3; M5-ENV-7): feedback given in one tab shows in the other, stays on
// the machine, and an image leaves the page unchanged.
//
// Given two tabs on a session with an assistant image, and every sender's
// destination set to a recording endpoint while upload is off. When the owner
// rates an answer with a note, leaves a remark with a category and retracts the
// rating in tab one, and then opens, switches to actual size, downloads, copies
// and drags the image. Then tab two shows the rating and its retraction with no
// reload, the endpoint received nothing, focus stays in the dialog, the image is
// drawn at its natural size, the downloaded and the desktop bytes equal the
// stored object, the clipboard holds a PNG and the composer gains a chip with no
// upload.
//
// The viewer's markup is step 57.10's (DH-D-UICHAT-9), so its gestures and the
// download run through the operator's driver.
//
// TEC-3 preflight: chromium (browser.Require's checks, then two tabs that run a script) and
// recording-collector with its tls-proxy. An input the run lacks records
// "dropped (environment unavailable: <service>)", a failing check "fail
// (preflight: <service>)"; neither skips.
//
// Cleanup: DSH_SCENARIO_UICHAT6_CLEANUP (over {keep}) deletes the desktop file
// and stops the collector and the proxy; the downloaded file, the session, the
// home and the browser profile are removed with the test.
//
// Inputs: DSH_BROWSER, the proxy's and the collector's (DH-E-HOST-3),
// DSH_SCENARIO_UICHAT6_SEED over {origin}, {home} and {out} writing
// {"session","image"} (the stored object's file), DSH_SCENARIO_UICHAT6_VIEWER
// over {origin}, {session}, {download} and {out} writing uichat6Viewer, and
// DSH_SCENARIO_UICHAT6_CLEANUP.
//
//dsh:scenario DH-E-UICHAT-6
func TestFeedbackFromTwoTabsAndAFileOutOfThePage(t *testing.T) {
	scenario.Run(t, "DH-E-UICHAT-6", scenario.Needs{Bin: true, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		m5Cleanup(t, s, "DSH_SCENARIO_UICHAT6_CLEANUP", "deletes the desktop file and stops the collector and the proxy; {keep} is true when their files are kept")
		proxy := preflightTLSProxy(t)
		col := preflightCollector(t, proxy)
		drive := m5Chromium(t, s)
		one, two, err := drive.twoTabs()
		m5Preflight(t, svcChromium, err)

		mark := col.mark
		_, origin := m5Launch(t, s, drive, proxy.env(), writeLayer(t, reportLayer(col.url)))
		uichat6UploadOff(t, drive, origin, col.url)
		var seeded struct{ Session, Image string }
		operatorJSON(t, "DSH_SCENARIO_UICHAT6_SEED", "makes a session with an assistant image",
			map[string]string{"origin": origin, "home": s.Home}, &seeded)

		drive.tabs = append(drive.tabs, one)
		drive.openSession(t, origin, seeded.Session)
		drive.tabs = append(drive.tabs, two)
		drive.openSession(t, origin, seeded.Session)
		drive.eval(t, `(window.dshNotReloaded = true)`, new(bool))

		// drive.active is tab two from here on; tab one is driven directly.
		if err := one.Click(".fb-control .fb-open"); err != nil {
			t.Fatal(err)
		}
		if err := one.SendKeys(`.fb-rate textarea[name="note"]`, "clear and short"); err != nil {
			t.Fatal(err)
		}
		if err := one.Click(`.fb-rate button[value="up"]`); err != nil {
			t.Fatal(err)
		}
		drive.awaitTrue(t, time.Minute, "the rating in tab two", `window.dshNotReloaded && document.querySelector('.fb-rated[data-rating="up"]')`)
		for _, err := range []error{
			one.Click(".fb-remark summary"),
			one.SendKeys(`.fb-remark textarea[name="text"]`, "the image helps"),
			one.Click(`.fb-remark button[type="submit"]`),
			one.WaitVisible(".fb-status"),
			one.WaitVisible(`.fb-rate button[value="none"]`),
		} {
			if err != nil {
				t.Fatalf("leaving a remark with its category: %v", err)
			}
		}
		if err := one.Click(`.fb-rate button[value="none"]`); err != nil {
			t.Fatal(err)
		}
		drive.awaitTrue(t, time.Minute, "the retraction in tab two", `window.dshNotReloaded && !document.querySelector('.fb-rated')`)

		download := filepath.Join(s.TempDir(), "image")
		var seen uichat6Viewer
		operatorJSON(t, "DSH_SCENARIO_UICHAT6_VIEWER", "opens the image, switches it to actual size, downloads it to {download}, copies and drags it, and writes {\"focusStayed\",\"actualSize\",\"clipboardPNG\",\"chip\",\"uploads\",\"desktop\"} to {out}",
			map[string]string{"origin": origin, "session": seeded.Session, "download": download}, &seen)
		if !seen.FocusStayed || !seen.ActualSize || !seen.ClipboardPNG || !seen.Chip || seen.Uploads != 0 {
			t.Errorf("the viewer: %+v; want focus kept, the actual size, a PNG copied, a chip and no upload", seen)
		}
		uichat6Same(t, "downloaded", download, seeded.Image)
		if seen.Desktop == "unsupported" {
			t.Log("dragging to the desktop: unsupported in this browser")
		} else {
			uichat6Same(t, "desktop", seen.Desktop, seeded.Image)
		}
		if got := col.since(t, mark); got != "" {
			t.Errorf("the recording endpoint received %q with upload off", got)
		}
	})
}

// uichat6UploadOff checks on the sharing page that a feedback or session upload
// would go to endpoint and that both are off, so an empty capture means that
// nothing was sent and not that nothing was aimed at it.
func uichat6UploadOff(t *testing.T, c *chromium, origin, endpoint string) {
	t.Helper()
	c.openSharing(t, origin)
	rows := c.sharingRows(t)
	for _, kind := range []string{"session-upload", "feedback"} {
		var to string
		c.eval(t, `document.querySelector('#sharing-`+kind+`-destination')?.textContent ?? ''`, &to)
		if rows[kind] != "off" || !strings.Contains(to, endpoint) {
			t.Fatalf("%s reads %q with destination %q, want off with %s", kind, rows[kind], to, endpoint)
		}
	}
}

// uichat6Same checks that the file at path holds the stored object's bytes.
func uichat6Same(t *testing.T, what, path, stored string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the %s file: %v", what, err)
	}
	want, err := os.ReadFile(stored)
	if err != nil {
		t.Fatalf("the stored object: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the %s file has %d bytes that differ from the stored object's %d", what, len(got), len(want))
	}
}

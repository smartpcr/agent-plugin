//go:build scenario

package scenarios

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The chat scenarios of DH-S-48 step 48.7 (implementation-plan Stage 10.3):
// DH-E-UICHAT-2, -3 and -4 (docs/harness/areas/ui-chat.md), run against the
// release candidate in the pinned Chromium (DSH_BROWSER). As in 48.6 the
// browser is the operator command's; the scenario owns the host (its layer,
// its restart, its log) and checks what the host admitted from the session log.

// startWebLayer starts the built dsh web on s's home with the layer text added
// (the launch link printed, never opened) and returns its origin, the host
// (whose output is the host log) and an idempotent graceful stop, also a
// cleanup, that fails the test when the host does not exit.
func startWebLayer(t *testing.T, s *scenario.S, layer string) (string, *dshHost, func()) {
	t.Helper()
	args := []string{"--home", s.Home, "--layer", writeLayer(t, s19NoOpen)}
	if layer != "" {
		args = append(args, "--layer", writeLayer(t, layer))
	}
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + s.Home}, s.Bin, append(args, "web")...)
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		select {
		case <-h.Process.Exited():
			return // killed, or ended by itself; the scenario checks which
		default:
		}
		if err := terminate(t, h); err != nil {
			t.Errorf("stopping the host: %v", err)
		}
		if !h.await(time.Minute) {
			t.Fatalf("the stopped host did not exit within a minute:\n%s", h.output())
		}
	}
	s.Cleanup(stop)
	return originOf(h.waitFor(t, 2*time.Minute, "a launch link", func(out string) string { return launchLink.FindString(plainText(out)) })), h, stop
}

// killHost is the forced rung alone (SIGKILL, TerminateProcess): the host gets
// no graceful shutdown to flush or tidy anything, so what a restart finds is
// what was durable when it died. It fails the test unless the host exited.
func killHost(t *testing.T, h *dshHost) {
	t.Helper()
	if err := h.Process.Kill(); err != nil {
		t.Fatalf("killing the host: %v", err)
	}
	if !h.await(time.Minute) {
		t.Fatalf("the killed host did not exit within a minute:\n%s", h.output())
	}
}

// signedIn exchanges the launch link h printed (the browser is given the
// origin only, so the link is still unused) for a client of the scenario's own.
func signedIn(t *testing.T, s *scenario.S, h *dshHost) *storageClient {
	t.Helper()
	return storageSignIn(t, s.Context(), storageLaunchLink(t, h, time.Minute))
}

// keepDir is a directory for the browser profile and saved pages, kept after a
// failed run and removed after a passed one.
func keepDir(t *testing.T, s *scenario.S) string {
	t.Helper()
	keep, err := os.MkdirTemp("", "dsh-"+strings.ToLower(s.ID)+"-")
	if err != nil {
		t.Fatal(err)
	}
	s.Cleanup(func() {
		if t.Failed() {
			t.Logf("kept for the failed run: %s", keep)
			return
		}
		_ = os.RemoveAll(keep)
	})
	return keep
}

// uichat2Report is what DSH_SCENARIO_UICHAT2_UI writes per phase.
type uichat2Report struct {
	Session string `json:"session"`
	// (1) how often the first message shows, per tab.
	FirstShown []int `json:"firstShown"`
	// (2) the dock's rows per tab, in order: each row's message id and
	// whether it is "queued" or "steering".
	QueueTabs [][]uichat2Row `json:"queueTabs"`
	// (3) the edit shows, and the edited row moved to steering.
	EditShown   bool `json:"editShown"`
	EditSteered bool `json:"editSteered"`
	// (4) queued rows still there after Stop.
	QueuedAfterStop int `json:"queuedAfterStop"`
	// (5) the route chosen with the control and again with /model, the choice
	// each tab's control shows, and every engine that crashed on the picker.
	Chosen        string   `json:"chosen"`
	ChosenCommand string   `json:"chosenCommand"`
	PickerTabs    []string `json:"pickerTabs"`
	Crashes       []string `json:"crashes"`
	// (6) the request id both sends of the cut connection carried.
	ResendID string `json:"resendId"`
	// (7) before the restart: the queued row's text and the draft typed; after
	// it: the rows and the draft the page shows.
	QueuedText    string   `json:"queuedText"`
	DraftText     string   `json:"draftText"`
	RestartQueued []string `json:"restartQueued"`
	RestartDraft  string   `json:"restartDraft"`
	// The CSP violations the page recorded (securitypolicyviolation), per tab.
	Violations []string `json:"violations"`
}

// uichat2Row is one row of the queue dock: its message id and its mode.
type uichat2Row struct {
	ID   string `json:"id"`
	Mode string `json:"mode"`
}

// uichat2Lists maps a dock row's mode to the inbox list that holds it.
var uichat2Lists = map[string]string{"queued": "next-turn", "steering": "next-step"}

func uichat2Misses(before, after uichat2Report) []string {
	var miss []string
	add := func(ok bool, format string, a ...any) {
		if !ok {
			miss = append(miss, fmt.Sprintf(format, a...))
		}
	}
	add(slices.Equal(before.FirstShown, []int{1, 1}), "step 1: the first message shows %v times per tab, want once in both", before.FirstShown)
	two := len(before.QueueTabs) == 2 && slices.Equal(before.QueueTabs[0], before.QueueTabs[1]) && len(before.QueueTabs[0]) == 2
	add(two && before.QueueTabs[0][0].Mode != before.QueueTabs[0][1].Mode && uichat2Lists[before.QueueTabs[0][0].Mode] != "" && uichat2Lists[before.QueueTabs[0][1].Mode] != "",
		"step 2: rows per tab %v, want the same one queued and one steering row in both", before.QueueTabs)
	add(before.EditShown && before.EditSteered, "step 3: edit shown %v, moved to steering %v", before.EditShown, before.EditSteered)
	add(before.QueuedAfterStop > 0, "step 4: no queued row after Stop")
	add(before.Chosen != "" && before.ChosenCommand == before.Chosen && slices.Equal(before.PickerTabs, []string{before.Chosen, before.Chosen}) && len(before.Crashes) == 0,
		"step 5: chose %q by the control and %q by /model, tabs show %q, crashes %q", before.Chosen, before.ChosenCommand, before.PickerTabs, before.Crashes)
	add(before.QueuedText != "" && slices.Contains(after.RestartQueued, before.QueuedText) && before.DraftText != "" && after.RestartDraft == before.DraftText,
		"step 7: after the restart rows %q draft %q; want %q queued and the draft %q", after.RestartQueued, after.RestartDraft, before.QueuedText, before.DraftText)
	add(len(before.Violations)+len(after.Violations) == 0, "the pages recorded CSP violations: %q", slices.Concat(before.Violations, after.Violations))
	return miss
}

// inboxStates folds the agent/inbox/spliced events of evs into every state the
// host's inbox held, in log order: the message ids of each list, in the order
// the list holds them.
func inboxStates(t *testing.T, evs []protocol.Event) []map[string][]string {
	t.Helper()
	lists := map[string][]string{}
	var states []map[string][]string
	for _, e := range ofType(evs, "agent/inbox/spliced") {
		var s jobs2Splice
		decode(t, e, &s)
		l := lists[s.List]
		pos := min(s.Position, len(l))
		end := min(pos+s.Removed, len(l))
		var in []string
		for _, m := range s.Inserted {
			in = append(in, m.ID)
		}
		lists[s.List] = slices.Concat(l[:pos], in, l[end:])
		state := map[string][]string{}
		for k, v := range lists {
			state[k] = slices.Clone(v)
		}
		states = append(states, state)
	}
	return states
}

// uichat2OrderMisses is step 2's "in the host's order": the rows a tab shows,
// taken by mode, are exactly a state the host's inbox held, each list in its
// own order. Tabs agreeing with each other on another order still miss.
func uichat2OrderMisses(rows []uichat2Row, states []map[string][]string) []string {
	shown := map[string][]string{}
	for _, r := range rows {
		shown[uichat2Lists[r.Mode]] = append(shown[uichat2Lists[r.Mode]], r.ID)
	}
	for _, st := range states {
		if len(rows) > 0 && shown[""] == nil && slices.Equal(shown["next-turn"], st["next-turn"]) && slices.Equal(shown["next-step"], st["next-step"]) {
			return nil
		}
	}
	return []string{fmt.Sprintf("step 2: the tabs show rows %v, which is no state the host's inbox held", rows)}
}

// uichat2LogMisses are the log's Then clauses: the resent message was admitted
// once (its id is the request id), a turn ended aborted by the user, and the
// last request header names the chosen route.
func uichat2LogMisses(t *testing.T, evs []protocol.Event, resendID, chosen string) []string {
	var miss []string
	ids, _ := promptTexts(t, evs)
	if n := len(slices.DeleteFunc(ids, func(id string) bool { return id != resendID })); resendID == "" || n != 1 {
		miss = append(miss, fmt.Sprintf("step 6: message %q admitted %d times, want once", resendID, n))
	}
	aborted, route := false, ""
	for _, e := range evs {
		var p struct {
			Reason struct{ Kind, Cause string } `json:"reason"`
			Route  string                       `json:"route"`
		}
		switch e.Type {
		case "turn/end":
			decode(t, e, &p)
			aborted = aborted || (p.Reason.Kind == "aborted" && p.Reason.Cause == "user")
		case "request/header":
			decode(t, e, &p)
			route = p.Route
		}
	}
	if !aborted {
		miss = append(miss, "step 4: no turn ended aborted by the user")
	}
	if chosen == "" || route != chosen {
		miss = append(miss, fmt.Sprintf("step 5: the last request header names route %q, want the chosen %q", route, chosen))
	}
	return miss
}

// TestSendQueueStopResend is the DH-E-UICHAT-2 scenario
// (docs/harness/areas/ui-chat.md; DH-D-UICHAT-1, DH-D-UICHAT-7; run in DH-S-48
// step 48.7 on Linux and Windows in the pinned Chromium; its picker step's
// Firefox walk is the manual checklist and its Safari half is not run,
// macos-return-stage).
//
// Given the built dsh web on a fresh home under DSH_SCENARIO_UICHAT2_LAYER (a
// replay whose turn runs for a known time), two tabs of the pinned Chromium on
// one session,
// When the operator command, phase "before-restart", (1) sends a message; (2)
// while it runs sends a second with Enter and a third with Ctrl+Enter; (3) edits
// the queued row and presses "Steer now"; (4) presses Stop; (5) chooses another
// route with the picker's control and with /model; (6) cuts the connection,
// presses Send, restores it and presses Send again; (7) leaves a message queued
// and a draft typed; then the host is killed (the forced rung alone, its exit
// verified) and restarted and the command, phase "after-restart", reads the page,
// Then the first message shows once in both tabs; one row is queued and one
// steering, alike in both tabs and as a state the host's inbox held (folded
// from the log's agent/inbox/spliced events); the edit shows and the row moves
// to steering;
// the turn ends aborted by the user with the queued row kept; both tabs show
// the choice, no engine crashed and the last request header names it; the
// resent message is admitted exactly once; after the restart the queued row
// and the draft are back; no page recorded a CSP violation.
// Cleanup: the hosts stop; the home and workspace are removed by scenario.Run;
// the kept directory (browser profile, export) after a passed run.
//
// Inputs: DSH_SCENARIO_UICHAT2_LAYER, a layer file over {home};
// DSH_SCENARIO_UICHAT2_UI, a command over {origin}, {workspace}, {session} (""
// before the restart), {phase}, {browser}, {keep} and {out} that writes a
// uichat2Report to {out}.
//
//dsh:scenario DH-E-UICHAT-2
func TestSendQueueStopResend(t *testing.T) {
	scenario.Run(t, "DH-E-UICHAT-2", scenario.Needs{
		Bin: true, Deadline: 40 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_UICHAT2_LAYER", "DSH_SCENARIO_UICHAT2_UI"},
	}, func(s *scenario.S) {
		layer := layerInput(t, "DSH_SCENARIO_UICHAT2_LAYER", "selects a replay whose turn keeps running", map[string]string{"home": s.Home})
		vars := map[string]string{"workspace": s.Workspace, "browser": os.Getenv("DSH_BROWSER"), "keep": keepDir(t, s), "session": ""}
		origin, h, _ := startWebLayer(t, s, layer)
		var before, after uichat2Report
		vars["origin"], vars["phase"] = origin, "before-restart"
		operatorJSON(t, "DSH_SCENARIO_UICHAT2_UI", "drives two tabs before the restart", vars, &before)
		if before.Session == "" {
			t.Fatal("DSH_SCENARIO_UICHAT2_UI named no session")
		}
		killHost(t, h)
		origin, _, _ = startWebLayer(t, s, layer)
		vars["origin"], vars["phase"], vars["session"] = origin, "after-restart", before.Session
		operatorJSON(t, "DSH_SCENARIO_UICHAT2_UI", "reads both tabs after the restart", vars, &after)
		evs := storedHistory(t, s, s.Home, before.Session)
		misses := uichat2Misses(before, after)
		misses = append(misses, uichat2LogMisses(t, evs, before.ResendID, before.Chosen)...)
		if len(before.QueueTabs) > 0 {
			misses = append(misses, uichat2OrderMisses(before.QueueTabs[0], inboxStates(t, evs))...)
		}
		for _, m := range misses {
			t.Error(m)
		}
		t.Logf("evidence: session %s, route %s, resent %s, rows %q", before.Session, before.Chosen, before.ResendID, before.QueueTabs)
	})
}

// uichat3Report is what DSH_SCENARIO_UICHAT3_UI writes per phase. Chip names
// are file names in text order.
type uichat3Report struct {
	Session string `json:"session"`
	// Each added file's chip: at the caret, inside the text, with progress.
	Added []uichat3Chip `json:"added"`

	// The reason each refused file's chip names, by file name.
	Refusals map[string]string `json:"refusals"`
	// Retry completed the cut transfer; Send was unavailable while a chip
	// uploaded and while one had failed.
	Retried           bool `json:"retried"`
	SendBlockedUpload bool `json:"sendBlockedUpload"`
	SendBlockedFail   bool `json:"sendBlockedFail"`
	// The chips after the two removals, after the reload, after the restart,
	// and in the sent bubble.
	Remaining    []string `json:"remaining"`
	ReloadChips  []string `json:"reloadChips"`
	RestartChips []string `json:"restartChips"`
	BubbleChips  []string `json:"bubbleChips"`
	// The chips' attachment refs (their data-ref): those kept, in text order,
	// and the two removed.
	Kept    []string `json:"kept"`
	Removed []string `json:"removed"`
	// The CSP violations the page recorded (securitypolicyviolation).
	Violations []string `json:"violations"`
}

// uichat3Chip is an added file's chip: at the caret, inside the text, with
// progress.
type uichat3Chip struct {
	Name     string `json:"name"`
	AtCaret  bool   `json:"atCaret"`
	InText   bool   `json:"inText"`
	Progress bool   `json:"progress"`
}

// attachmentMark is the model-visible placeholder of an attachment token.
var attachmentMark = regexp.MustCompile(`\[attachment (\d+): ([^\]]+)\]`)

// sentAttachments are the attachment names text carries, in order, when they
// are numbered 1..n; nil otherwise.
func sentAttachments(text string) []string {
	var names []string
	for i, m := range attachmentMark.FindAllStringSubmatch(text, -1) {
		if m[1] != strconv.Itoa(i+1) {
			return nil
		}
		names = append(names, m[2])
	}
	return names
}

func uichat3Misses(before, after uichat3Report, refused map[string]string, sent []string) []string {
	var miss []string
	add := func(ok bool, format string, a ...any) {
		if !ok {
			miss = append(miss, fmt.Sprintf(format, a...))
		}
	}
	add(len(before.Added) >= 3, "%d chips added, want the image, the text file and the pasted image", len(before.Added))
	for _, c := range before.Added {
		add(c.AtCaret && c.InText && c.Progress, "chip %s: at the caret %v, in the text %v, progress %v", c.Name, c.AtCaret, c.InText, c.Progress)
	}
	for name, reason := range refused {
		add(before.Refusals[name] != "" && strings.Contains(before.Refusals[name], reason), "%s: chip names %q, want %q", name, before.Refusals[name], reason)
	}
	add(before.Retried && before.SendBlockedUpload && before.SendBlockedFail, "retry completed %v; Send blocked while uploading %v, after a failure %v", before.Retried, before.SendBlockedUpload, before.SendBlockedFail)
	add(len(before.Remaining) > 0 && slices.Equal(before.ReloadChips, before.Remaining) && slices.Equal(after.RestartChips, before.Remaining),
		"chips %q, after the reload %q, after the restart %q; want them where they were", before.Remaining, before.ReloadChips, after.RestartChips)
	add(slices.Equal(after.BubbleChips, before.Remaining) && slices.Equal(sent, before.Remaining),
		"the bubble shows %q and the message carries %q; want exactly %q in text order", after.BubbleChips, sent, before.Remaining)
	add(len(before.Violations)+len(after.Violations) == 0, "the page recorded CSP violations: %q", slices.Concat(before.Violations, after.Violations))
	return miss
}

// uichat3Limit is the attachment size limit; no stored object reaches it.
const uichat3Limit = 512 << 20

// storedBlobs is every object in home's blob store (blobs/v1/<kind>/<2 hex>/
// <digest>) by its ref ("kind:digest"), and every staged file (blobs/tmp) as
// "tmp:<sha256 of its bytes>", with its size. A staged file's name is random,
// so its bytes are hashed: a refusal that left them staged is then found by
// the refused file's digest like a published object.
func storedBlobs(t *testing.T, home string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	root := filepath.Join(home, "blobs")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch p := strings.Split(filepath.ToSlash(rel), "/"); {
		case len(p) == 4 && p[0] == "v1" && slices.Contains([]string{"image", "file", "data"}, p[1]) && strings.HasPrefix(p[3], p[2]):
			out[p[1]+":"+p[3]] = info.Size()
		case len(p) == 2 && p[0] == "tmp":
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			sum := sha256.New()
			if _, err := io.Copy(sum, f); err != nil {
				return err
			}
			out["tmp:"+hex.EncodeToString(sum.Sum(nil))] = info.Size()
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("listing the blob store: %v", err)
	}
	return out
}

// digestOf is the digest part of an attachment ref ("kind:digest").
func digestOf(ref string) string {
	_, d, _ := strings.Cut(ref, ":")
	return d
}

// uichat3StoreMisses are UICHAT-3's storage clauses. Each refusal stored
// nothing: no object, published or staged, holds a refused file's bytes
// (refused are their sha256 digests), nothing reaches the size limit, and no
// staged file is left once the host has stopped (the store removes its staging
// file whether a save succeeds or fails, storage/blob Put). The removed
// objects are collectable: stored, yet cited neither by the draft (read before
// the send) nor by the session log. The kept ones stay referenced: the draft
// holds exactly them in text order and the log cites each.
func uichat3StoreMisses(stored map[string]int64, refused, kept, removed, draft []string, log string) []string {
	var miss []string
	add := func(ok bool, format string, a ...any) {
		if !ok {
			miss = append(miss, fmt.Sprintf(format, a...))
		}
	}
	for ref, size := range stored {
		add(size < uichat3Limit, "the store holds %s of %d bytes, at or over the limit a refusal stores nothing of", ref, size)
		add(!slices.Contains(refused, digestOf(ref)), "the store holds %s, a refused file's bytes", ref)
		add(!strings.HasPrefix(ref, "tmp:"), "a staged file (%d bytes, %s) is left after the host stopped: a save did not clean up", size, ref)
	}
	add(len(removed) == 2, "%d removed refs reported, want the two removed chips'", len(removed))
	for _, r := range removed {
		_, ok := stored[r]
		add(ok && digestOf(r) != "", "removed %q is no stored object", r)
		add(!slices.Contains(draft, r), "removed %q is still in the draft, so it is not collectable", r)
		add(digestOf(r) == "" || !strings.Contains(log, digestOf(r)), "removed %q is cited by the log, so it is not collectable", r)
	}
	add(len(kept) > 0 && slices.Equal(draft, kept), "the draft holds %q, want the kept %q", draft, kept)
	for _, k := range kept {
		_, ok := stored[k]
		add(ok && digestOf(k) != "" && strings.Contains(log, digestOf(k)), "kept %q: stored %v, cited by the log %v", k, ok, digestOf(k) != "" && strings.Contains(log, digestOf(k)))
	}
	return miss
}

// TestAttachmentChips is the DH-E-UICHAT-3 scenario
// (docs/harness/areas/ui-chat.md; DH-D-UICHAT-4; run in DH-S-48 step 48.7 on
// Linux and Windows in the pinned Chromium).
//
// Given the built dsh web on a fresh home, the pinned Chromium signed in as the
// owner, and in {files} a small image, a text file, a file over the 512 MiB
// limit (sparse), a corrupt image and a folder,
// When the operator command, phase "before-restart", types a sentence and picks
// the image at its middle, drops the text file, pastes an image, drops the
// three refused items, cuts the connection during an upload and presses Retry,
// removes one chip with Backspace and one with Remove, and reloads; then the
// host is restarted and the command, phase "after-restart", reads the chips and
// sends,
// Then each file appears at once as a chip at the caret inside the text with
// its progress; the oversized file and the corrupt image name
// attachment/too-large and attachment/invalid-image and the folder is refused;
// Retry completes; Send is unavailable while a chip uploads or has failed; the
// chips are where they were after the reload and the restart; and the admitted
// message carries exactly those attachments, numbered in text order, as its
// bubble shows. Each refusal stored nothing: no blob, published or staged,
// holds a refused file's bytes, nothing reaches the limit and no staged file is
// left after the host stopped. The removed chips'
// objects are collectable (stored, cited by neither the draft read through the
// host's composer route before the restart nor the log) while the kept ones
// are in the draft in text order and cited by the log; no page recorded a CSP
// violation.
// Cleanup: the hosts stop; home, workspace and files are removed by
// scenario.Run; the kept directory after a passed run.
//
// Inputs: DSH_SCENARIO_UICHAT3_UI, a command over {origin}, {workspace},
// {session}, {files}, {phase}, {browser}, {keep} and {out} that writes a
// uichat3Report to {out}.
//
//dsh:scenario DH-E-UICHAT-3
func TestAttachmentChips(t *testing.T) {
	scenario.Run(t, "DH-E-UICHAT-3", scenario.Needs{
		Bin: true, Deadline: 40 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_UICHAT3_UI"},
	}, func(s *scenario.S) {
		files := filepath.Join(t.TempDir(), "files")
		var img strings.Builder
		if err := png.Encode(&img, image.NewGray(image.Rect(0, 0, 4, 4))); err != nil {
			t.Fatal(err)
		}
		bodies := map[string]string{"small.png": img.String(), "notes.txt": "attached notes\n", "corrupt.png": "\x89PNG\r\n\x1a\nnot an image", "folder/inner.txt": "refused folder content\n"}
		for name, body := range bodies {
			path := filepath.Join(files, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		big, err := os.Create(filepath.Join(files, "oversized.bin"))
		if err == nil {
			err = big.Truncate(513 << 20)
			_ = big.Close()
		}
		if err != nil {
			t.Fatal(err)
		}

		vars := map[string]string{"workspace": s.Workspace, "files": files, "browser": os.Getenv("DSH_BROWSER"), "keep": keepDir(t, s), "session": ""}
		origin, h, stop := startWebLayer(t, s, "")
		var before, after uichat3Report
		vars["origin"], vars["phase"] = origin, "before-restart"
		operatorJSON(t, "DSH_SCENARIO_UICHAT3_UI", "adds, refuses, retries and removes attachments", vars, &before)
		if before.Session == "" {
			t.Fatal("DSH_SCENARIO_UICHAT3_UI named no session")
		}
		draft := readDraft(t, signedIn(t, s, h), before.Session).refs
		stop()
		origin, _, stop = startWebLayer(t, s, "")
		vars["origin"], vars["phase"], vars["session"] = origin, "after-restart", before.Session
		operatorJSON(t, "DSH_SCENARIO_UICHAT3_UI", "reads the chips after the restart and sends", vars, &after)
		stop()

		evs := storedHistory(t, s, s.Home, before.Session)
		_, texts := promptTexts(t, evs)
		if len(texts) != 1 {
			t.Fatalf("the host admitted %d prompts, want the one sent", len(texts))
		}
		sent := sentAttachments(texts[0])
		refused := map[string]string{"oversized.bin": "attachment/too-large", "corrupt.png": "attachment/invalid-image", "folder": "@"}
		misses := uichat3Misses(before, after, refused, sent)
		var log strings.Builder
		for _, e := range evs {
			log.Write(e.Data)
		}
		var refusedDigests []string
		for _, name := range []string{"corrupt.png", "folder/inner.txt"} {
			sum := sha256.Sum256([]byte(bodies[name]))
			refusedDigests = append(refusedDigests, hex.EncodeToString(sum[:]))
		}
		misses = append(misses, uichat3StoreMisses(storedBlobs(t, s.Home), refusedDigests, before.Kept, before.Removed, draft, log.String())...)
		for _, m := range misses {
			t.Error(m)
		}
		t.Logf("evidence: session %s sent attachments %q (refs %q), removed %q", before.Session, sent, before.Kept, before.Removed)
	})
}

// uichat4Report is what DSH_SCENARIO_UICHAT4_UI writes: whether the strip
// warned before sending, the page sources it saved (transcript, list, rail, and
// the transcript after the reveal's reload) by name, and the value the reveal
// showed.
// It also carries the CSP violations the pages recorded.
type uichat4Report struct {
	Session    string            `json:"session"`
	Warned     bool              `json:"warned"`
	Pages      map[string]string `json:"pages"`
	Revealed   string            `json:"revealed"`
	Violations []string          `json:"violations"`
}

// uichat4Pages are the page sources DH-E-UICHAT-4 reads for the key.
var uichat4Pages = []string{"transcript", "list", "rail", "reloaded"}

func uichat4Misses(r uichat4Report, key string) []string {
	var miss []string
	if !r.Warned {
		miss = append(miss, "the strip did not warn before sending")
	}
	for _, name := range uichat4Pages {
		data, err := os.ReadFile(r.Pages[name])
		switch {
		case err != nil || len(data) == 0:
			miss = append(miss, fmt.Sprintf("page %s: no saved source (%v)", name, err))
		case strings.Contains(string(data), key):
			miss = append(miss, fmt.Sprintf("page %s holds the full key", name))
		}
	}
	if r.Revealed != key {
		miss = append(miss, fmt.Sprintf("the reveal showed %q, want the key", r.Revealed))
	}
	if len(r.Violations) > 0 {
		miss = append(miss, fmt.Sprintf("the pages recorded CSP violations: %q", r.Violations))
	}
	return miss
}

// TestCredentialMaskedEverywhere is the DH-E-UICHAT-4 scenario
// (docs/harness/areas/ui-chat.md; DH-D-UICHAT-5; run in DH-S-48 step 48.7 on
// Linux and Windows in the pinned Chromium).
//
// Given the built dsh web on a fresh home logging at debug level to the host's
// output, the pinned Chromium signed in as the owner, and a canary GitHub token
// made for this run (a published format of the mask table),
// When the operator command types {message}, which holds the key, waits for the
// draft save, sends, opens the session list and the turn rail, reveals the
// value and reloads, saving each page source into {keep},
// Then the strip warned; no saved page source holds the key, and the reloaded
// one masks it again; the reveal showed it; no page recorded a CSP violation;
// the log and the session export hold
// the original; the host log holds neither the key nor the message text.
// Cleanup: the host stops; the home, which holds the key's only copy, and the
// workspace are removed by scenario.Run; the kept directory after a passed run.
//
// Inputs: DSH_SCENARIO_UICHAT4_UI, a command over {origin}, {workspace},
// {message}, {browser}, {keep} and {out} that writes a uichat4Report to {out}.
//
//dsh:scenario DH-E-UICHAT-4
func TestCredentialMaskedEverywhere(t *testing.T) {
	scenario.Run(t, "DH-E-UICHAT-4", scenario.Needs{
		Bin: true, Deadline: 20 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_UICHAT4_UI"},
	}, func(s *scenario.S) {
		var b [18]byte
		_, _ = rand.Read(b[:])
		key := "ghp_" + hex.EncodeToString(b[:])
		prose := "keep this canary for the masking walk"
		origin, h, stop := startWebLayer(t, s, "- id: logging\n  merge:\n    level: debug\n")
		var r uichat4Report
		operatorJSON(t, "DSH_SCENARIO_UICHAT4_UI", "sends a key and reads every page", map[string]string{
			"origin": origin, "workspace": s.Workspace, "message": prose + ": " + key,
			"browser": os.Getenv("DSH_BROWSER"), "keep": keepDir(t, s),
		}, &r)
		if r.Session == "" {
			t.Fatal("DSH_SCENARIO_UICHAT4_UI named no session")
		}
		for _, m := range uichat4Misses(r, key) {
			t.Error(m)
		}
		stop()
		if out := h.output(); strings.Contains(out, key) || strings.Contains(out, prose) {
			t.Errorf("the host log holds the key %v, the message text %v", strings.Contains(out, key), strings.Contains(out, prose))
		}
		if _, texts := promptTexts(t, storedHistory(t, s, s.Home, r.Session)); len(texts) != 1 || !strings.Contains(texts[0], key) {
			t.Errorf("the log's prompts %d, want one holding the original key", len(texts))
		}
		if ex := runDsh(t, time.Minute, []string{"DSH_HOME=" + s.Home}, s.Bin, "--home", s.Home, "session", "export", r.Session, "--out", "-"); ex.code != 0 || !strings.Contains(ex.stdout, key) {
			t.Errorf("the session export (exit %d) does not hold the original key", ex.code)
		}
	})
}

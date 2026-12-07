//go:build scenario

package scenarios

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	_ "time/tzdata" // the expected occurrence is computed with the same embedded zone data on any runner

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// DH-E-JOBS-6 (DH-S-48 step 48.1, run by Stage 10.3 on the clean Windows VM),
// and the view and model scenarios of step 48.10: DH-E-VIEW-6
// (docs/harness/areas/session-views.md) and DH-E-LLM-5 (llm.md).

// jobs6Zone and jobs6At are the schedule DH-E-JOBS-6 creates: daily at 09:30
// in a zone whose daylight saving moves by half an hour.
const (
	jobs6Zone           = "Australia/Lord_Howe"
	jobs6Hour, jobs6Min = 9, 30
)

// jobs6Report is what DSH_SCENARIO_JOBS6_RUN writes, from the clean VM.
type jobs6Report struct {
	// The VM's `dsh --version` line, what `where go` found ("" for none) and
	// ZONEINFO there.
	Version  string `json:"version"`
	Go       string `json:"go"`
	Zoneinfo string `json:"zoneinfo"`
	// The schedule was accepted at Created; Next is the next occurrence and
	// ZoneSource the zone data source the host status reads back.
	Accepted   bool      `json:"accepted"`
	Created    time.Time `json:"created"`
	Next       time.Time `json:"next"`
	ZoneSource string    `json:"zoneSource"`
}

// jobs6Next is the published rule's next occurrence of daily hour:min in loc
// strictly after now.
func jobs6Next(now time.Time, hour, min int, loc *time.Location) time.Time {
	l := now.In(loc)
	next := time.Date(l.Year(), l.Month(), l.Day(), hour, min, 0, 0, loc)
	if !next.After(now) {
		next = time.Date(l.Year(), l.Month(), l.Day()+1, hour, min, 0, 0, loc)
	}
	return next.UTC()
}

func jobs6Misses(r jobs6Report, version string, loc *time.Location) []string {
	var miss []string
	add := func(ok bool, format string, a ...any) {
		if !ok {
			miss = append(miss, fmt.Sprintf(format, a...))
		}
	}
	add(version != "" && r.Version == version, "the VM runs %q, want the candidate %q", r.Version, version)
	add(r.Go == "" && r.Zoneinfo == "", "the VM is not clean: go %q, ZONEINFO %q", r.Go, r.Zoneinfo)
	add(r.Accepted && !r.Created.IsZero(), "the schedule was not accepted")
	if want := jobs6Next(r.Created, jobs6Hour, jobs6Min, loc); !r.Next.Equal(want) {
		miss = append(miss, fmt.Sprintf("the next occurrence is %s, want %s (daily %02d:%02d %s after %s)", r.Next.UTC().Format(time.RFC3339), want.Format(time.RFC3339), jobs6Hour, jobs6Min, jobs6Zone, r.Created.UTC().Format(time.RFC3339)))
	}
	add(r.ZoneSource == "embedded", "the status reports zone data from %q, want embedded", r.ZoneSource)
	return miss
}

// TestZonedScheduleOnCleanWindows is the DH-E-JOBS-6 scenario
// (docs/harness/areas/jobs-schedule-goal-plan.md; DH-D-JOBS-4; impl.md step
// 48.1, run by DH-S-48 Stage 10.3 on the clean Windows VM, no browser).
//
// Given the clean Windows VM DSH_CLEAN_VM_WIN (no Go installation, ZONEINFO
// unset) holding the release candidate the runner bound (DSH_BIN is its
// executable) and an empty temporary home there,
// When DSH_SCENARIO_JOBS6_RUN creates a daily 09:30 schedule in
// Australia/Lord_Howe through the host's schedule route (schedule.create, POST
// /schedules of the candidate's `dsh web`; dsh has no schedule command) and
// reads it back with the host status,
// Then the VM ran the candidate and is clean; the schedule is accepted; its
// next occurrence is the published rule's for its creation instant (computed
// here with the embedded zone data); the status reports the embedded zone data
// as the source.
// Cleanup: the command deletes the schedule and the VM's home.
//
// Inputs: DSH_CLEAN_VM_WIN, the VM's ssh alias; DSH_SCENARIO_JOBS6_RUN, a
// command over {vm}, {zone}, {at} and {out} that writes a jobs6Report.
//
//dsh:scenario DH-E-JOBS-6
func TestZonedScheduleOnCleanWindows(t *testing.T) {
	scenario.Run(t, "DH-E-JOBS-6", scenario.Needs{
		Bin: true, Deadline: 20 * time.Minute,
		Env: []string{"DSH_CLEAN_VM_WIN", "DSH_SCENARIO_JOBS6_RUN"},
	}, func(s *scenario.S) {
		loc, err := time.LoadLocation(jobs6Zone)
		if err != nil {
			t.Fatal(err)
		}
		v := runDsh(t, time.Minute, nil, s.Bin, "--version")
		version, _, _ := strings.Cut(strings.TrimSpace(v.stdout), "\n")
		var r jobs6Report
		operatorJSON(t, "DSH_SCENARIO_JOBS6_RUN", "creates the zoned schedule on the clean VM and reads the status", map[string]string{
			"vm": os.Getenv("DSH_CLEAN_VM_WIN"), "zone": jobs6Zone, "at": fmt.Sprintf("%02d:%02d", jobs6Hour, jobs6Min),
		}, &r)
		for _, m := range jobs6Misses(r, strings.TrimSpace(version), loc) {
			t.Error(m)
		}
		t.Logf("evidence: %s on the VM, next %s, zone data %s", r.Version, r.Next.UTC().Format(time.RFC3339), r.ZoneSource)
	})
}

// view6Hit is one search result the page shows.
type view6Hit struct {
	Seq     int64  `json:"seq"`
	Snippet string `json:"snippet"`
}

// view6Report is what the "check" phase of DSH_SCENARIO_VIEW6_UI writes.
type view6Report struct {
	// The results each query shows.
	Hits map[string][]view6Hit `json:"hits"`
	// The export's final status on the page, and the downloaded archive.
	Complete  bool   `json:"complete"`
	Omissions int    `json:"omissions"`
	Archive   string `json:"archive"`
	// The transcript the copy put on the clipboard.
	Transcript string   `json:"transcript"`
	Violations []string `json:"violations"`
}

// view6Queries are the two searches: an English word and a two-character
// Chinese one, each in one message the seed phase sends.
var view6Queries = []string{"harbour", "天气"}

// cutLine is the transcript's statement of its cut.
var cutLine = regexp.MustCompile(`Cut: (\d+) committed events`)

// archiveManifest is the part of the archive's manifest.json the checks read.
type archiveManifest struct {
	Sessions []struct {
		Entry   string `json:"entry"`
		Session string `json:"session"`
		Parent  string `json:"parent"`
	} `json:"sessions"`
	Omitted []struct {
		Session string `json:"session"`
		Name    string `json:"name"`
	} `json:"omitted"`
}

// readArchive is the archive's manifest and the bytes of its entries.
func readArchive(path string) (archiveManifest, map[string][]byte, error) {
	var m archiveManifest
	zr, err := zip.OpenReader(path)
	if err != nil {
		return m, nil, err
	}
	defer zr.Close()
	entries := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return m, nil, err
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return m, nil, err
		}
		entries[f.Name] = data
	}
	return m, entries, json.Unmarshal(entries["manifest.json"], &m)
}

// exportEvents are the event lines of a session export (gzip or not): every
// line but the header and the trailer.
func exportEvents(data []byte) []string {
	if zr, err := gzip.NewReader(bytes.NewReader(data)); err == nil {
		if plain, err := io.ReadAll(zr); err == nil {
			data = plain
		}
	}
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, 64<<20)
	for sc.Scan() {
		if l := sc.Text(); strings.HasPrefix(l, `{"seq":`) {
			lines = append(lines, l)
		}
	}
	return lines
}

// exportValid reports why data (gzip or not) is not a whole export of session
// (session/store/sqlite export.go): the header {"dsh_export":1,"session":
// {"id":session},...}, one {"seq":...} line per event, and the trailer
// {"dsh_export_end":{"events":n,"sha256":h}} where n counts the event lines
// and h is the SHA-256 of every byte before the trailer. nil when it is.
func exportValid(data []byte, session string) error {
	if zr, err := gzip.NewReader(bytes.NewReader(data)); err == nil {
		plain, err := io.ReadAll(zr)
		if err != nil {
			return fmt.Errorf("gzip: %w", err)
		}
		data = plain
	}
	if !bytes.HasSuffix(data, []byte("\n")) {
		return errors.New("does not end in a newline")
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) < 2 {
		return fmt.Errorf("%d lines, want a header and a trailer", len(lines))
	}
	var head struct {
		Format  int `json:"dsh_export"`
		Session *struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &head); err != nil || head.Format != 1 || head.Session == nil || head.Session.ID != session {
		return fmt.Errorf("header %.120q is no format-1 export of session %s", lines[0], session)
	}
	last := lines[len(lines)-1]
	var end struct {
		End *struct {
			Events int    `json:"events"`
			SHA256 string `json:"sha256"`
		} `json:"dsh_export_end"`
	}
	if err := json.Unmarshal([]byte(last), &end); err != nil || end.End == nil {
		return fmt.Errorf("no trailer: the last line is %.120q", last)
	}
	for _, l := range lines[1 : len(lines)-1] {
		if !strings.HasPrefix(l, `{"seq":`) {
			return fmt.Errorf("line %.120q is no event", l)
		}
	}
	sum := sha256.Sum256(data[:len(data)-len(last)-1])
	if n := len(lines) - 2; end.End.Events != n || end.End.SHA256 != hex.EncodeToString(sum[:]) {
		return fmt.Errorf("the trailer counts %d events with digest %s; the file holds %d with digest %s", end.End.Events, end.End.SHA256, n, hex.EncodeToString(sum[:]))
	}
	return nil
}

// sessionSection is session's part of a Markdown transcript
// (session/transcript): from its "# Session <id>" heading to the next
// session's, "" when it has none.
func sessionSection(transcript, session string) string {
	head := "# Session " + session + "\n"
	i := strings.Index(transcript, head)
	if i < 0 {
		return ""
	}
	rest := transcript[i+len(head):]
	if j := strings.Index(rest, "\n# Session "); j >= 0 {
		rest = rest[:j]
	}
	return head + rest
}

// logImage, logBlock and logMessage are the parts of a persisted
// vocab.Message a log-scope transcript shows.
type logImage struct {
	MediaType string `json:"media_type"`
	Ref       string `json:"ref"`
}

type logBlock struct {
	Text *struct {
		Text string `json:"text"`
	} `json:"text"`
	Reasoning *struct {
		Text     string `json:"text"`
		Redacted bool   `json:"redacted"`
	} `json:"reasoning"`
	ToolUse *struct {
		ID   string          `json:"id"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"tool_use"`
	ToolResult *struct {
		CallID  string `json:"call_id"`
		IsError bool   `json:"is_error"`
		Parts   []struct {
			Text *struct {
				Text string `json:"text"`
			} `json:"text"`
			Image *logImage `json:"image"`
		} `json:"parts"`
	} `json:"tool_result"`
	Image *logImage `json:"image"`
}

type logMessage struct {
	Role   string     `json:"role"`
	Blocks []logBlock `json:"blocks"`
}

// fence is text in a backtick fence longer than any backtick run it holds.
func fence(info, text string) string {
	n, run := 3, 0
	for _, c := range text {
		if c == '`' {
			run++
			n = max(n, run+1)
		} else {
			run = 0
		}
	}
	f := strings.Repeat("`", n)
	return f + info + "\n" + strings.TrimSuffix(text, "\n") + "\n" + f + "\n"
}

// renderMessage is m's blocks as a transcript writes them: text as is, the
// rest fenced or labelled.
func renderMessage(m logMessage) string {
	var b strings.Builder
	for _, k := range m.Blocks {
		switch {
		case k.Text != nil:
			b.WriteString(k.Text.Text + "\n")
		case k.Reasoning != nil && k.Reasoning.Redacted:
			b.WriteString("_reasoning (redacted)_\n")
		case k.Reasoning != nil:
			b.WriteString(fence("reasoning", k.Reasoning.Text))
		case k.ToolUse != nil:
			fmt.Fprintf(&b, "**Tool use** `%s` (%s)\n\n", k.ToolUse.Name, k.ToolUse.ID)
			b.WriteString(fence("json", string(k.ToolUse.Args)))
		case k.ToolResult != nil:
			label := "**Tool result**"
			if k.ToolResult.IsError {
				label = "**Tool error**"
			}
			fmt.Fprintf(&b, "%s (%s)\n\n", label, k.ToolResult.CallID)
			var parts []string
			for _, p := range k.ToolResult.Parts {
				switch {
				case p.Text != nil:
					parts = append(parts, p.Text.Text)
				case p.Image != nil:
					parts = append(parts, fmt.Sprintf("[image %s %s]", p.Image.MediaType, p.Image.Ref))
				}
			}
			b.WriteString(fence("", strings.Join(parts, "\n")))
		case k.Image != nil:
			fmt.Fprintf(&b, "[image %s %s]\n", k.Image.MediaType, k.Image.Ref)
		}
	}
	return b.String()
}

// renderLog is what a log-scope transcript of evs (seq 0 on, in order) holds
// after its "Scope:" line, as session/transcript's logEvent and writeMessage
// write it: every event, in seq order, then the cut and any open turn.
func renderLog(evs []protocol.Event) (string, error) {
	var b strings.Builder
	open, openSeq := 0, int64(-1)
	for _, e := range evs {
		at := func() (string, error) {
			ts, err := time.Parse(time.RFC3339Nano, e.Time)
			return ts.UTC().Format(time.RFC3339), err
		}
		var p struct {
			Turn   int `json:"turn"`
			Reason struct {
				Kind string `json:"kind"`
			} `json:"reason"`
			Message *logMessage `json:"message"`
			CallID  string      `json:"call_id"`
			Name    string      `json:"name"`
		}
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return "", fmt.Errorf("seq %d (%s): %w", e.Seq, e.Type, err)
		}
		switch e.Type {
		case "turn/start":
			ts, err := at()
			if err != nil {
				return "", err
			}
			open, openSeq = p.Turn, e.Seq
			fmt.Fprintf(&b, "\n## Turn %d · seq %d · %s\n", p.Turn, e.Seq, ts)
		case "turn/end":
			open, openSeq = 0, -1
			fmt.Fprintf(&b, "\n_Turn %d ended (%s) · seq %d_\n", p.Turn, p.Reason.Kind, e.Seq)
		case "user/message", "assistant/message", "tool/result", "system/message", "developer/message":
			ts, err := at()
			if err != nil {
				return "", err
			}
			if p.Message == nil {
				return "", fmt.Errorf("seq %d (%s) holds no message", e.Seq, e.Type)
			}
			fmt.Fprintf(&b, "\n### %s · seq %d · %s\n\n", p.Message.Role, e.Seq, ts)
			b.WriteString(renderMessage(*p.Message))
		case "assistant/attempt":
			ts, err := at()
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "\n### assistant attempt, not used · seq %d · %s\n\n", e.Seq, ts)
			if p.Message != nil {
				b.WriteString(renderMessage(*p.Message))
			}
		case "tool/call":
			fmt.Fprintf(&b, "\n_Tool call `%s` (%s) · seq %d_\n", p.Name, p.CallID, e.Seq)
		default:
			fmt.Fprintf(&b, "\n_%s · seq %d_\n", e.Type, e.Seq)
		}
	}
	fmt.Fprintf(&b, "\n---\n\nCut: %d committed events", len(evs))
	if len(evs) > 0 {
		fmt.Fprintf(&b, " (seq 0 to %d)", len(evs)-1)
	}
	b.WriteString(".\n")
	if openSeq >= 0 {
		fmt.Fprintf(&b, "\n**Open turn %d** (from seq %d): it has not ended; text not yet committed is not shown.\n", open, openSeq)
	}
	return b.String(), nil
}

// transcriptMisses checks the copied transcript against session's log: its
// section states a cut n within the log and, after its "Scope: log" line, is
// exactly the log-scope rendering of events 0 to n-1 -- every entry with its
// content, in order -- and the cut.
func transcriptMisses(transcript, session string, evs []protocol.Event) []string {
	sec := sessionSection(transcript, session)
	if sec == "" {
		return []string{fmt.Sprintf("the copied transcript has no section for session %s", session)}
	}
	cut := cutLine.FindStringSubmatch(sec)
	n := -1
	if cut != nil {
		n, _ = strconv.Atoi(cut[1])
	}
	if n <= 0 || n > len(evs) {
		return []string{fmt.Sprintf("the copied transcript states cut %d, want one within the session's %d events", n, len(evs))}
	}
	for i, e := range evs[:n] {
		if e.Seq != int64(i) {
			return []string{fmt.Sprintf("the session's log holds seq %d at %d: no whole log to compare the transcript with", e.Seq, i)}
		}
	}
	head := "# Session " + session + "\n\nScope: log"
	rest, ok := strings.CutPrefix(sec, head)
	line, body, _ := strings.Cut(rest, "\n")
	if !ok || (line != "" && !strings.HasPrefix(line, " · origin: ")) {
		return []string{fmt.Sprintf("the copied transcript's section for session %s does not open with %q", session, head)}
	}
	text, err := renderLog(evs[:n])
	if err != nil {
		return []string{fmt.Sprintf("the session's log does not render: %v", err)}
	}
	got, want := strings.Split(strings.TrimRight(body, "\n"), "\n"), strings.Split(strings.TrimRight(text, "\n"), "\n")
	entry := ""
	for i := 0; i < max(len(got), len(want)); i++ {
		g, w := "(end)", "(end)"
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
			if strings.HasPrefix(w, "#") || strings.HasPrefix(w, "_") {
				entry = w
			}
		}
		if g != w {
			return []string{fmt.Sprintf("the copied transcript of session %s is not its log below cut %d: in the entry %q, line %d is %q, want %q", session, n, entry, i+1, g, w)}
		}
	}
	return nil
}

// view6Misses checks the report, the archive and the command's export file of
// session sid against its stored events; image is the deleted attachment.
func view6Misses(t *testing.T, r view6Report, sid, image string, evs []protocol.Event, cli []byte) []string {
	var miss []string
	add := func(ok bool, format string, a ...any) {
		if !ok {
			miss = append(miss, fmt.Sprintf(format, a...))
		}
	}
	text := map[int64]string{}
	for _, e := range evs {
		var v any
		_ = json.Unmarshal(e.Data, &v)
		text[e.Seq] = fmt.Sprint(v)
	}
	for _, q := range view6Queries {
		hits := r.Hits[q]
		add(len(hits) > 0, "search %q shows nothing", q)
		for _, h := range hits {
			add(strings.Contains(h.Snippet, q) && strings.Contains(text[h.Seq], q), "search %q: hit at seq %d (snippet %q) is not an event holding it", q, h.Seq, h.Snippet)
		}
	}
	add(r.Complete && r.Omissions == 1, "the page shows the export complete %v with %d omissions, want complete with one", r.Complete, r.Omissions)
	m, entries, err := readArchive(r.Archive)
	if err != nil {
		return append(miss, fmt.Sprintf("the downloaded archive does not open: %v", err))
	}
	root, child := "", false
	for _, e := range m.Sessions {
		if e.Session == sid {
			root = e.Entry
		}
		child = child || (e.Parent == sid && e.Session != sid)
		data, ok := entries[e.Entry]
		var err error
		if ok {
			err = exportValid(data, e.Session)
		}
		add(ok && err == nil, "the archive's entry %q for session %s: present %v, not a whole export: %v", e.Entry, e.Session, ok, err)
	}
	add(len(m.Sessions) == 2 && root != "" && child, "the manifest lists sessions %v, want the session and its subagent", m.Sessions)
	add(len(m.Omitted) == 1 && m.Omitted[0].Name == image, "the manifest omits %v, want only %s", m.Omitted, image)
	cliErr := exportValid(cli, sid)
	add(cliErr == nil, "the command's export file is not a whole export of session %s: %v", sid, cliErr)
	got, want := exportEvents(cli), exportEvents(entries[root])
	add(len(got) > 0 && slices.Equal(got, want), "the command's file holds %d events, the download's %s %d, want the same entries", len(got), root, len(want))
	miss = append(miss, transcriptMisses(r.Transcript, sid, evs)...)
	return append(miss, cspMisses(r.Violations)...)
}

// TestSearchExportCopy is the DH-E-VIEW-6 scenario
// (docs/harness/areas/session-views.md; DH-D-VIEW-6, DH-D-VIEW-8; run in
// DH-S-48 step 48.10 on Linux and Windows in the pinned Chromium).
//
// Given the built dsh web on a fresh home under DSH_SCENARIO_VIEW6_LAYER (a
// replay that delegates to one subagent), and a session the operator command's
// phase "seed" makes with an English and a Chinese message and one image
// attachment, whose stored file the scenario then deletes,
// When the phase "check" searches for "harbour" and for "天气", downloads the
// archive, copies the transcript; and the scenario runs dsh session export
// --out for the same session,
// Then both searches show events holding the word with snippets; the page
// shows the export complete with one omission; the archive opens, holds the
// session and its subagent, each entry a whole export of its session, and its
// manifest names only the missing image; the copied transcript states a cut
// within the log and, after its scope line, is exactly the log-scope
// rendering of the events below it (session/transcript: every entry with its
// content, in order, the English and the Chinese message among them); the
// command's file is a whole export of the session holding the same events as
// the download's entry; no page recorded a CSP violation.
// Cleanup: the host stops; home, workspace and files are removed by
// scenario.Run; the kept directory (download) after a passed run.
//
// Inputs: DSH_SCENARIO_VIEW6_LAYER over {home}; DSH_SCENARIO_VIEW6_UI, a
// command over {origin}, {workspace}, {image}, {english}, {chinese},
// {session} ("" when seeding), {phase}, {browser}, {keep} and {out} that
// writes the session id (seed) or a view6Report (check).
//
//dsh:scenario DH-E-VIEW-6
func TestSearchExportCopy(t *testing.T) {
	scenario.Run(t, "DH-E-VIEW-6", scenario.Needs{
		Bin: true, Deadline: 30 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_VIEW6_LAYER", "DSH_SCENARIO_VIEW6_UI"},
	}, func(s *scenario.S) {
		picture := filepath.Join(t.TempDir(), "harbour.png")
		var img bytes.Buffer
		if err := png.Encode(&img, image.NewGray(image.Rect(0, 0, 4, 4))); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(picture, img.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		layer := layerInput(t, "DSH_SCENARIO_VIEW6_LAYER", "replays answers and one subagent delegation", map[string]string{"home": s.Home})
		origin, _, _ := startWebLayer(t, s, layer)
		keep := keepDir(t, s)
		vars := map[string]string{"origin": origin, "workspace": s.Workspace, "image": picture, "english": "The harbour report is ready.", "chinese": "请查看天气报告。",
			"session": "", "phase": "seed", "browser": os.Getenv("DSH_BROWSER"), "keep": keep}
		var seed struct {
			Session string `json:"session"`
		}
		operatorJSON(t, "DSH_SCENARIO_VIEW6_UI", "makes the session in two scripts with an image and a subagent", vars, &seed)
		if seed.Session == "" {
			t.Fatal("DSH_SCENARIO_VIEW6_UI named no session")
		}
		sum := sha256.Sum256(img.Bytes())
		var held []string
		for ref := range storedBlobs(t, s.Home) {
			if digestOf(ref) == hex.EncodeToString(sum[:]) {
				held = append(held, ref)
			}
		}
		if len(held) != 1 {
			t.Fatalf("the store holds the image as %q, want one object", held)
		}
		kind, d, _ := strings.Cut(held[0], ":")
		if err := os.Remove(filepath.Join(s.Home, "blobs", "v1", kind, d[:2], d)); err != nil {
			t.Fatalf("deleting the attachment's file: %v", err)
		}
		var r view6Report
		vars["session"], vars["phase"] = seed.Session, "check"
		operatorJSON(t, "DSH_SCENARIO_VIEW6_UI", "searches, downloads the archive and copies the transcript", vars, &r)
		out := filepath.Join(keep, "cli.dshx")
		if ex := runDsh(t, time.Minute, []string{"DSH_HOME=" + s.Home}, s.Bin, "--home", s.Home, "session", "export", seed.Session, "--out", out); ex.code != 0 {
			t.Fatalf("dsh session export exited %d: %s", ex.code, ex.stderr)
		}
		cli, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range view6Misses(t, r, seed.Session, filepath.Base(picture), storedHistory(t, s, s.Home, seed.Session), cli) {
			t.Error(m)
		}
		t.Logf("evidence: session %s, hits %v, archive %s", seed.Session, r.Hits, r.Archive)
	})
}

// proxyRequest is one line of the recording proxy's log.
type proxyRequest struct {
	At      time.Time         `json:"at"`
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// readProxyLog reads the proxy's JSON-lines log.
func readProxyLog(t *testing.T, path string) []proxyRequest {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the proxy's log: %v", err)
	}
	var out []proxyRequest
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		var q proxyRequest
		if err := json.Unmarshal([]byte(l), &q); err != nil {
			t.Fatalf("a proxy log line is not a request: %v", err)
		}
		out = append(out, q)
	}
	return out
}

// llm5Report is what DSH_SCENARIO_LLM5_UI writes.
type llm5Report struct {
	Session string `json:"session"`
	// When the picker was opened, then the ends of: the first turn, the idle
	// wait, the turn with the three items on, the turn with the off-switch on.
	Started time.Time   `json:"started"`
	Marks   []time.Time `json:"marks"`
	// The models the picker shows as unavailable.
	Unavailable []string `json:"unavailable"`
	Violations  []string `json:"violations"`
}

// identifying are header-name parts that would identify the user, the machine
// or the installation.
var identifying = []string{"x-dsh", "installation", "session", "machine", "device", "hostname", "user-id", "client-id"}

// llm5Misses checks the proxy's requests against the report. listing is the
// catalogue's path, items the three contributions' marks in a request body,
// newer the models listed above the build's compatibility version.
func llm5Misses(r llm5Report, reqs []proxyRequest, listing string, items, newer []string) []string {
	if len(r.Marks) != 4 || r.Started.IsZero() {
		return []string{fmt.Sprintf("the report names %d marks and start %v, want four and the picker's", len(r.Marks), r.Started)}
	}
	var miss []string
	add := func(ok bool, format string, a ...any) {
		if !ok {
			miss = append(miss, fmt.Sprintf(format, a...))
		}
	}
	in := func(q proxyRequest, from, to time.Time) bool { return q.At.After(from) && !q.At.After(to) }
	listed, idle := 0, 0
	turns := make([][]proxyRequest, 4)
	bounds := []time.Time{r.Started, r.Marks[0], r.Marks[1], r.Marks[2], r.Marks[3]}
	for _, q := range reqs {
		isListing := strings.Contains(q.URL, listing)
		switch {
		case isListing && in(q, bounds[0], bounds[1]):
			listed++
		case isListing && in(q, bounds[1], bounds[2]):
			idle++
		}
		for i := range turns {
			if !isListing && in(q, bounds[i], bounds[i+1]) {
				turns[i] = append(turns[i], q)
			}
		}
		h := map[string]string{}
		for k, v := range q.Headers {
			h[strings.ToLower(k)] = v
		}
		add(h["user-agent"] == "dsh", "%s %s: User-Agent %q, want dsh", q.Method, q.URL, h["user-agent"])
		for k := range h {
			add(!slices.ContainsFunc(identifying, func(p string) bool { return strings.Contains(k, p) }), "%s %s: identifying header %s", q.Method, q.URL, k)
		}
		add(!strings.Contains(q.Body, `"dsh_`), "%s %s: a dsh_ body field", q.Method, q.URL)
	}
	add(listed == 1 && idle == 0, "(1) %d listing requests on use and %d while idle, want one and none", listed, idle)
	has := func(phase int, all bool) bool {
		for _, q := range turns[phase] {
			n := 0
			for _, it := range items {
				if strings.Contains(q.Body, it) {
					n++
				}
			}
			if (all && n != len(items)) || (!all && n != 0) {
				return false
			}
		}
		return len(turns[phase]) > 0
	}
	add(len(items) == 3 && has(0, false), "(1) the first turn's requests carry an optional item, or there are none")
	add(has(2, true), "(2) the turn with the items on does not carry exactly the three in each request")
	add(has(3, false), "(3) the turn after the off-switch still carries an item, or there are none")
	for _, m := range newer {
		add(slices.Contains(r.Unavailable, m), "model %s, listed above the compatibility version, is not shown unavailable (%q)", m, r.Unavailable)
	}
	return append(miss, cspMisses(r.Violations)...)
}

// TestOnlyModelRequestLeaves is the DH-E-LLM-5 scenario
// (docs/harness/areas/llm.md; DH-D-LLM-2, DH-D-LLM-5; run in DH-S-48 step
// 48.10 on Linux and Windows in the pinned Chromium; claude-session).
//
// Given a fresh home with default settings under DSH_SCENARIO_LLM5_LAYER on
// the signed-in Claude Code route, and the recording proxy
// (DSH_SCENARIO_LLM5_PROXY over {log}, service logging-proxy) terminating TLS
// with a test authority the layer adds,
// When the operator command (1) opens the model picker, runs one turn and
// leaves the host idle past the listing age; (2) turns on Installation,
// Session and the inventory contribution and runs one turn; (3) turns on the
// off-switch and runs one turn,
// Then in (1) the proxy saw one listing request on use and none while idle;
// every request says User-Agent: dsh with no identifying header and no dsh_
// body field; in (2) each model request carries exactly the three items; in
// (3) none does; the models listed above the compatibility version show as
// unavailable; no page recorded a CSP violation.
// Cleanup: the proxy and the host stop; home and the proxy's log are removed by
// scenario.Run and the test; the operator removes the test authority.
//
// Inputs: DSH_SCENARIO_LLM5_PROXY, DSH_SCENARIO_LLM5_PROXY_URL;
// DSH_SCENARIO_LLM5_LAYER over {home}, {route} and {model};
// DSH_SCENARIO_CLAUDE_CODE_MODEL; DSH_SCENARIO_LLM5_LISTING, the catalogue's
// path; DSH_SCENARIO_LLM5_ITEMS, the three items' marks; DSH_SCENARIO_LLM5_NEWER,
// the models listed above the compatibility version; DSH_SCENARIO_LLM5_UI, a
// command over {origin}, {workspace}, {route}, {model}, {browser}, {keep} and
// {out} that writes an llm5Report.
//
//dsh:scenario DH-E-LLM-5
func TestOnlyModelRequestLeaves(t *testing.T) {
	scenario.Run(t, "DH-E-LLM-5", scenario.Needs{
		Bin: true, Deadline: 40 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_LLM5_PROXY", "DSH_SCENARIO_LLM5_PROXY_URL", "DSH_SCENARIO_LLM5_LAYER", "DSH_SCENARIO_CLAUDE_CODE_MODEL",
			"DSH_SCENARIO_LLM5_LISTING", "DSH_SCENARIO_LLM5_ITEMS", "DSH_SCENARIO_LLM5_NEWER", "DSH_SCENARIO_LLM5_UI"},
	}, func(s *scenario.S) {
		log := filepath.Join(t.TempDir(), "proxy.log")
		startShellTree(t, expand(need(t, "DSH_SCENARIO_LLM5_PROXY", "the recording proxy"), map[string]string{"log": log}))
		proxy := need(t, "DSH_SCENARIO_LLM5_PROXY_URL", "the proxy's address")
		name := claudeCodeRoute.model(t)
		layer := layerInput(t, "DSH_SCENARIO_LLM5_LAYER", "a layer on the signed-in Claude Code route trusting the proxy's authority", map[string]string{"home": s.Home, "route": claudeCodeRoute.ID, "model": name})
		args := []string{"--home", s.Home, "--layer", writeLayer(t, s19NoOpen), "--layer", writeLayer(t, layer), "web"}
		h := startDshOnTerminal(t, []string{"DSH_HOME=" + s.Home, "HTTPS_PROXY=" + proxy, "HTTP_PROXY=" + proxy, "NO_PROXY="}, s.Bin, args...)
		origin := originOf(h.waitFor(t, 2*time.Minute, "a launch link", func(out string) string { return launchLink.FindString(plainText(out)) }))
		var r llm5Report
		operatorJSON(t, "DSH_SCENARIO_LLM5_UI", "runs the three turns", map[string]string{
			"origin": origin, "workspace": s.Workspace, "route": claudeCodeRoute.ID, "model": name, "browser": os.Getenv("DSH_BROWSER"), "keep": keepDir(t, s),
		}, &r)
		reqs := readProxyLog(t, log)
		for _, m := range llm5Misses(r, reqs, need(t, "DSH_SCENARIO_LLM5_LISTING", "the catalogue's path"),
			needList(t, "DSH_SCENARIO_LLM5_ITEMS", "the three items' marks"), needList(t, "DSH_SCENARIO_LLM5_NEWER", "the newer models")) {
			t.Error(m)
		}
		t.Logf("evidence: session %s, %d proxied requests", r.Session, len(reqs))
	})
}

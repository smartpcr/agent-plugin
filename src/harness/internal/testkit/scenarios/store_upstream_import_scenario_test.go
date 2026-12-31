//go:build scenario

package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

const (
	// svcUpstreamSessions is service:upstream-sessions (architecture.md TEC-3).
	svcUpstreamSessions = "upstream-sessions"

	store3Older = "upstream/format-unsupported"
)

// TestRealUpstreamSessionsAreImportedAndAnOlderOneRefused is DH-E-STORE-3
// (docs/harness/areas/session-store.md; Stage 3.8, batch 50.9; M5-TC-13;
// DH-D-STORE-10).
//
// Given a session root a published upstream release wrote, copied in as data:
// at format 4 a plain session, one with a subagent child and one compacted, and
// one session still at an older format; and an empty home. When `dsh import
// upstream` runs with --dry-run, then for real, then each imported session is
// opened in the web UI. Then the dry run names the same sessions and writes
// nothing; every format-4 session is imported once and its derived message
// history equals the one upstream's own export recorded; the older session is
// refused whole with a message that says to upgrade it with upstream; the web
// page of each shows its last message; and the upstream files are
// byte-identical afterwards.
//
// TEC-3 preflight: the header of every session file is read; the root holds at
// least one format-4 session and one older by those headers, and upstream's
// export of every format-4 session is beside it. The kinds of the format-4
// sessions are the root's: the log lists what each header says. An unset
// root records "dropped (environment unavailable: upstream-sessions)"
// (D-M5-5), a root that lacks one "fail (preflight: upstream-sessions)".
//
// Cleanup: the host is stopped and the home removed; the upstream root is only
// read and stays, and the refusal report is logged.
//
// Inputs: DSH_UPSTREAM_SESSIONS_DIR, the root, and beside it <root>.export/,
// upstream's own export of each format-4 session: <id>.json, a JSON array of
// the derived messages in order, each {"role","text"}, its text the
// concatenated text parts (a tool result's included).
//
//dsh:scenario DH-E-STORE-3
func TestRealUpstreamSessionsAreImportedAndAnOlderOneRefused(t *testing.T) {
	scenario.Run(t, "DH-E-STORE-3", scenario.Needs{Bin: true, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		root, err := filepath.Abs(m5Input(t, svcUpstreamSessions, "DSH_UPSTREAM_SESSIONS_DIR", "a session root written by a published upstream release"))
		m5Preflight(t, svcUpstreamSessions, err)
		want, older, err := store3Root(root)
		m5Preflight(t, svcUpstreamSessions, err)
		t.Logf("preflight %s: %d format-4 sessions and %d older under %s", svcUpstreamSessions, len(want), len(older), root)
		drive := m5Chromium(t, s)
		sources := store3Digests(t, root)

		t.Logf("evidence: versions: %s", strings.TrimSpace(dshIn(t, s, time.Minute, nil, "--version").stdout))
		before := homeListing(t, s.Home)
		t.Logf("evidence: home before import: %q", before)

		dry := store3Import(t, s, root, "--dry-run")
		store3Same(t, "the dry run", dry, want, older)
		if got := homeListing(t, s.Home); got != before {
			t.Errorf("the dry run changed the home from %q to %q", before, got)
		}
		done := store3Import(t, s, root)
		store3Same(t, "the import", done, want, older)
		t.Logf("evidence: home after import: %q", homeListing(t, s.Home))
		for _, r := range done.Refusals {
			t.Logf("refused %s: %s: %s", r.File, r.Reason, r.Message)
		}
		again := store3Import(t, s, root)
		if len(again.Sessions) != 0 || len(again.AlreadyImported) != len(want) {
			t.Errorf("importing again imported %d sessions and lists %d of %d as already imported", len(again.Sessions), len(again.AlreadyImported), len(want))
		}

		for id, history := range want {
			r := dshIn(t, s, time.Minute, nil, "session", "export", id)
			if r.code != 0 {
				t.Fatalf("exporting %s exited %d: %s", id, r.code, r.stderr)
			}
			got, err := store3Derived(exportLines(t, r.stdout))
			if err != nil {
				t.Fatalf("deriving the history of %s: %v", id, err)
			}
			if !slices.Equal(got, history) {
				t.Errorf("session %s derives %d messages, upstream's export %d:\ngot  %q\nwant %q", id, len(got), len(history), got, history)
			}
		}

		_, origin := m5Launch(t, s, drive, nil)
		for id, history := range want {
			if err := drive.active(t).Navigate(origin + "/sessions/" + id); err != nil {
				t.Fatalf("opening %s: %v", id, err)
			}
			last := history[len(history)-1]
			drive.awaitTrue(t, time.Minute, "session "+id+"'s last message in the web UI", fmt.Sprintf(
				`(document.querySelector('#transcript[data-session=%q]')?.textContent || '').replace(/\s+/g, '').includes(%s)`,
				id, jsString(strings.Join(strings.Fields(last.Text), ""))))
		}
		if after := store3Digests(t, root); after != sources {
			t.Errorf("the upstream files changed:\nbefore\n%s\nafter\n%s", sources, after)
		}
	})
}

// store3Message is one message of a derived history.
type store3Message struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// store3Result is `dsh import upstream --json`.
type store3Result struct {
	Sessions, AlreadyImported []struct {
		ID     string
		Events int
	}
	Refusals []struct{ File, Reason, Message string }
}

// store3File matches a session file and captures the generation its name gives.
var store3File = regexp.MustCompile(`^session(?:\.v([0-9]+))?\.jsonl(?:\.zstd)?$`)

// store3Format reads the header of the newest session file in dir, as upstream
// picks it: the session's id and format, or format -1 when dir holds none. The
// header decides, never the name: a session.v4.jsonl may still hold format 3.
func store3Format(dir string) (id string, format int, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", 0, err
	}
	file, named := "", -1
	for _, e := range entries {
		if m := store3File.FindStringSubmatch(e.Name()); m != nil && !e.IsDir() {
			if n, _ := strconv.Atoi(m[1]); n > named {
				file, named = filepath.Join(dir, e.Name()), n
			}
		}
	}
	if file == "" {
		return "", -1, nil
	}
	line, err := scenario.FirstLine(file)
	if err != nil {
		return "", 0, fmt.Errorf("the header of %s: %w", file, err)
	}
	var h struct {
		Type, ID string
		Version  *int
	}
	if err := json.Unmarshal(line, &h); err != nil || h.Type != "session" || h.ID == "" || h.Version == nil {
		return "", 0, fmt.Errorf("the first line of %s is no session header with an id and a version (%v)", file, err)
	}
	if *h.Version > 4 || named < 4 && *h.Version == 4 {
		return "", 0, fmt.Errorf("the header of %s says format %d, which is neither format 4 under its own name nor older", file, *h.Version)
	}
	return h.ID, *h.Version, nil
}

// store3Root reads the upstream root's own files: upstream's export of each
// format-4 session by id, and the directories of the sessions whose header
// still has an older format.
func store3Root(root string) (map[string][]store3Message, []string, error) {
	want, older := map[string][]store3Message{}, []string{}
	dirs, err := filepath.Glob(filepath.Join(root, "--*--", "*"))
	if err != nil {
		return nil, nil, err
	}
	for _, dir := range dirs {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			continue
		}
		id, format, err := store3Format(dir)
		if err != nil {
			return nil, nil, err
		}
		if format < 4 {
			if format >= 0 {
				older = append(older, filepath.Base(dir))
			}
			continue
		}
		b, err := os.ReadFile(filepath.Join(root+".export", id+".json"))
		if err != nil {
			return nil, nil, fmt.Errorf("upstream's own export: %w", err)
		}
		var history []store3Message
		if err := json.Unmarshal(b, &history); err != nil || len(history) == 0 {
			return nil, nil, fmt.Errorf("upstream's export of %s holds %d messages: %v", id, len(history), err)
		}
		want[id] = history
	}
	if len(want) == 0 || len(older) == 0 {
		return nil, nil, fmt.Errorf("%s holds %d sessions whose header says format 4 and %d older ones, want at least one of each", root, len(want), len(older))
	}
	return want, older, nil
}

// store3Import runs `dsh import upstream` on root. The older session is refused
// each time, so the run exits non-zero with its result still on stdout.
func store3Import(t *testing.T, s *scenario.S, root string, flags ...string) store3Result {
	t.Helper()
	r := dshIn(t, s, 10*time.Minute, nil, append([]string{"import", "upstream", root, "--json"}, flags...)...)
	var out store3Result
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatalf("dsh import upstream %v exited %d without its JSON result: %v\n%s%s", flags, r.code, err, r.stdout, r.stderr)
	}
	if r.code == 0 {
		t.Errorf("dsh import upstream %v exited 0 with %d refusals", flags, len(out.Refusals))
	}
	return out
}

// store3Same checks that got lists exactly the sessions of want, each once, and
// refuses exactly the older ones with upstream's upgrade named.
func store3Same(t *testing.T, what string, got store3Result, want map[string][]store3Message, older []string) {
	t.Helper()
	var ids []string
	for _, x := range got.Sessions {
		if ids = append(ids, x.ID); x.Events == 0 {
			t.Errorf("%s lists %s with no event", what, x.ID)
		}
	}
	slices.Sort(ids)
	var all []string
	for id := range want {
		all = append(all, id)
	}
	slices.Sort(all)
	if !slices.Equal(ids, all) {
		t.Errorf("%s lists %q, want %q", what, ids, all)
	}
	if len(got.Refusals) != len(older) {
		t.Errorf("%s refuses %+v, want the older sessions %q only", what, got.Refusals, older)
	}
	for _, r := range got.Refusals {
		if r.Reason != store3Older || !strings.Contains(r.Message, "upgrade the session with upstream") ||
			!slices.ContainsFunc(older, func(id string) bool { return strings.Contains(filepath.ToSlash(r.File), "/"+id+"/") }) {
			t.Errorf("%s refuses %+v, want one of %q with %s and upstream's upgrade named", what, r, older, store3Older)
		}
	}
}

// store3Derived is the message history an export's events leave: op 1 appends
// its message and op 2 puts it in the place of the seqs start to end.
func store3Derived(lines []map[string]any) ([]store3Message, error) {
	type placed struct {
		seq float64
		m   store3Message
	}
	var surface []placed
	for _, l := range lines {
		op, _ := l["op"].(float64)
		if op == 0 {
			continue
		}
		raw, _ := l["data"].(string)
		m, err := store3Text(raw)
		if err != nil {
			return nil, fmt.Errorf("seq %v: %w", l["seq"], err)
		}
		seq, _ := l["seq"].(float64)
		at := len(surface)
		switch op {
		case 1:
		case 2:
			start, _ := l["start"].(float64)
			end, _ := l["end"].(float64)
			in := func(p placed) bool { return p.seq >= start && p.seq <= end }
			if at = slices.IndexFunc(surface, in); at < 0 {
				return nil, fmt.Errorf("seq %v replaces %v to %v, which hold no message", seq, start, end)
			}
			surface = slices.DeleteFunc(surface, in)
		default:
			return nil, fmt.Errorf("seq %v has surface op %v", seq, op)
		}
		surface = slices.Insert(surface, at, placed{seq, m})
	}
	var out []store3Message
	for _, p := range surface {
		out = append(out, p.m)
	}
	if len(out) == 0 {
		return nil, errors.New("the export derives no message")
	}
	return out, nil
}

// store3Text is a stored message's role and text parts.
func store3Text(data string) (store3Message, error) {
	type text struct {
		Text *struct{ Text string }
	}
	var d struct {
		Message struct {
			Role   string
			Blocks []struct {
				text
				ToolResult *struct{ Parts []text } `json:"tool_result"`
			}
		}
	}
	if err := json.Unmarshal([]byte(data), &d); err != nil {
		return store3Message{}, err
	}
	m := store3Message{Role: d.Message.Role}
	for _, b := range d.Message.Blocks {
		parts := []text{b.text}
		if b.ToolResult != nil {
			parts = b.ToolResult.Parts
		}
		for _, p := range parts {
			if p.Text != nil {
				m.Text += p.Text.Text
			}
		}
	}
	return m, nil
}

// store3Digests is every file under root and its digest, sorted.
func store3Digests(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err == nil {
			lines = append(lines, sha256Digest(b)+" "+filepath.ToSlash(p))
		}
		return err
	}); err != nil {
		t.Fatalf("reading %s: %v", root, err)
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

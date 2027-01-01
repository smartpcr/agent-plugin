//go:build scenario

package scenarios

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// svcVendorChatExport is service:vendor-chat-export (architecture.md TEC-3).
const svcVendorChatExport = "vendor-chat-export"

// TestVendorChatExportIsImportedTwice is DH-E-XINSPECT-4
// (docs/harness/areas/x-inspector-timeline.md; Stage 9.6, batch 56.10;
// DH-D-XINSPECT-7).
//
// Given an archive the tester exported from their own account on the vendor's chat
// website, a scratch home with one workspace, a real browser and the signed-in
// Claude Code route. When `dsh import chat` runs with --dry-run, then for real; the
// sessions with an image, a web search and a regenerated reply are opened in the web
// UI; a message is sent in one; the same archive is imported again; and, on copies
// of the home as it was before, an import is killed part-way and run again. Then the
// dry run leaves the home as it was; the session list grows by exactly the planned
// conversations, with the website's titles and dates; the page shows the image, the
// search as links and the branch the website showed; the model answers from the
// imported history; the second import changes no list and counts every conversation
// as already imported; and after the kill no half-written session is listed and the
// second run completes the rest.
//
// Not covered: the contract imports through the web form, kills the host and looks
// at a staging file. The harness has no such form and no staging file: the command
// line is the one way in.
//
// Preflight: the archive exists, opens as a ZIP, has its manifest and holds the
// three kinds of conversation. The batch's runner preflights the route. An unset
// input records "dropped (environment unavailable: vendor-chat-export)" (D-M5-5), a
// bad archive "fail (preflight: vendor-chat-export)".
//
// Cleanup: the hosts are stopped and the homes, the workspace and the staged copy
// removed. The archive is private: nothing here logs a title or a text of it, and
// the tester deletes it from the machine.
//
// Input: DSH_VENDOR_CHAT_EXPORT, the archive's path.
//
//dsh:scenario DH-E-XINSPECT-4
func TestVendorChatExportIsImportedTwice(t *testing.T) {
	scenario.Run(t, "DH-E-XINSPECT-4", scenario.Needs{Bin: true, Deadline: 60 * time.Minute}, func(s *scenario.S) {
		archive, err := filepath.Abs(m5Input(t, svcVendorChatExport, "DSH_VENDOR_CHAT_EXPORT", "a ZIP exported from the vendor's chat website"))
		m5Preflight(t, svcVendorChatExport, err)
		export, err := chatExport(archive)
		m5Preflight(t, svcVendorChatExport, err)
		t.Logf("preflight %s: %d conversations: %d with an image, %d with a web search, %d with a regenerated reply", svcVendorChatExport,
			len(export), len(chatKind(export, chatHasImage)), len(chatKind(export, chatHasLink)), len(chatKind(export, chatHasBranch)))
		drive := m5Chromium(t, s)
		model := claudeCodeRoute.model(t)
		t.Logf("evidence: scratch home: %q", filepath.ToSlash(s.Home))
		owner := chatOwnerSessions(t, s)
		t.Logf("evidence: owner session list before: %s", owner)

		staged := filepath.Join(s.TempDir(), "export.zip")
		digest := chatStage(t, archive, staged)
		before := homeListing(t, s.Home)
		var dry chatDoc
		chatImport(t, s, s.Home, staged, &dry, "--dry-run")
		if got := homeListing(t, s.Home); got != before {
			t.Errorf("the dry run changed the home from %q to %q", before, got)
		}
		planned := map[string]string{} // title by conversation
		for _, c := range dry.Plan.Conversations {
			if c.Status != "import" {
				t.Errorf("the dry run on an empty home lists conversation %s as %s", c.Conversation, c.Status)
			}
			planned[c.Conversation] = c.Title
		}
		for _, k := range dry.Plan.Skipped {
			t.Logf("skipped conversation %s: %s", k.Conversation, k.Reason)
		}
		t.Logf("evidence: conversations to import: %d", len(planned))

		// The workspace the sessions join is added in the web UI.
		web := chatWeb(t, s, drive, model)
		workspace := web.workspace(t, s.Workspace)
		web.stop()
		fresh := s.TempDir()
		chatCopyDB(t, s.Home, fresh)

		empty := chatSessions(t, s, s.Home)
		t.Logf("evidence: session list before the first import: %s", chatIDs(empty))
		var first chatDoc
		took, written := chatWatched(t, s, func(tmp []string) time.Duration {
			return chatImport(t, s, s.Home, staged, &first, append(tmp, "--workspace", workspace)...)
		}, filepath.Dir(staged))
		all := chatSessions(t, s, s.Home)
		t.Logf("evidence: session list after the first import: %s", chatIDs(all))
		if len(first.Result.Sessions) != len(planned) || len(all)-len(empty) != len(planned) {
			t.Fatalf("the first import reports %d sessions and the list grew by %d, want the %d planned", len(first.Result.Sessions), len(all)-len(empty), len(planned))
		}
		// Both the plan and the result list the conversations in the order imported.
		sessions := map[string]string{} // by conversation
		for i, c := range dry.Plan.Conversations {
			id := first.Result.Sessions[i]
			sessions[c.Conversation] = id
			at := slices.IndexFunc(all, func(x chatSession) bool { return x.ID == id })
			if at < 0 {
				t.Fatalf("the list lacks session %s, which the import reports", id)
			}
			if e := export[c.Conversation]; !e.Times[all[at].CreatedAt.UnixMilli()] {
				t.Errorf("session %s has the date %s, which no message of conversation %s has", id, all[at].CreatedAt, c.Conversation)
			} else if got, want := chatLetters(c.Title), chatLetters(e.Title); got == "" && want != "" || !strings.HasPrefix(want, got) {
				t.Errorf("conversation %s is imported under another title than the website gives it", c.Conversation)
			}
		}

		web = chatWeb(t, s, drive, model)
		open := func(kind func(chatConversation) bool, what string) (chatConversation, string) {
			for _, c := range chatKind(export, kind) {
				if sid, ok := sessions[c.ID]; ok {
					drive.openSession(t, web.origin, sid)
					t.Logf("opened session %s, which has %s", sid, what)
					web.await(t, "the title of the conversation with "+what, fmt.Sprintf(chatTitleSays, jsString("/sessions/"+sid), jsString(chatLetters(planned[c.ID]))))
					return c, sid
				}
			}
			t.Fatalf("no conversation with %s was imported", what)
			return chatConversation{}, ""
		}
		open(chatHasImage, "an image")
		web.await(t, "the image", `(() => { const i = document.querySelector('#transcript img.fa-thumb'); i?.scrollIntoView(); return i?.complete && i.naturalWidth > 0; })()`)
		c, _ := open(chatHasLink, "a web search")
		web.await(t, "the search as a link", fmt.Sprintf(
			`[...document.querySelectorAll('#transcript .t-assistant a[href]')].some((a) => a.href === new URL(%s).href)`, jsString(c.Link)))
		c, sid := open(chatHasBranch, "a regenerated reply")
		web.await(t, "the branch the website showed", fmt.Sprintf(chatPageSays, jsString(c.Shown)))
		if web.holds(fmt.Sprintf(chatPageSays, jsString(c.Other))) {
			t.Errorf("session %s shows the reply the website had replaced", sid)
		}

		// The answer holds words only the imported history has, so it is compared,
		// never logged.
		answer, client := web.ask(t, s, sid, model, "Repeat the first message I sent in this conversation, word for word and in its own language, and write nothing else.")
		if !strings.Contains(chatLetters(answer), c.Question) {
			t.Errorf("the model's answer of %d bytes does not repeat the imported conversation's first question", len(answer))
		}
		t.Logf("evidence: versions: Claude Code %s; Chromium %s", client, s19Version(t, drive.active(t)))
		web.stop()

		t.Logf("evidence: session list before the second import: %s", chatIDs(chatSessions(t, s, s.Home)))
		var second chatDoc
		_, again := chatWatched(t, s, func(tmp []string) time.Duration {
			return chatImport(t, s, s.Home, staged, &second, append(tmp, "--workspace", workspace)...)
		}, filepath.Dir(staged))
		last := chatSessions(t, s, s.Home)
		t.Logf("evidence: session list after the second import: %s", chatIDs(last))
		if len(second.Result.Sessions) != 0 || second.Result.AlreadyImported != len(planned) || chatIDs(last) != chatIDs(all) {
			t.Errorf("the second import reports %d sessions and %d already imported of %d, and the list went from %d to %d",
				len(second.Result.Sessions), second.Result.AlreadyImported, len(planned), len(all), len(last))
		}
		t.Logf("evidence: paths written by the imports: %s", chatJSON(chatUnion(written, again)))

		chatKilled(t, s, fresh, staged, workspace, all, took)

		if got := chatStage(t, archive, staged); got != digest {
			t.Errorf("the archive changed during the run")
		}
		after := chatOwnerSessions(t, s)
		t.Logf("evidence: owner session list after: %s", after)
		if after != owner {
			t.Errorf("the owner's session list changed from %s to %s", owner, after)
		}
	})
}

// chatPageSays is true when the letters (chatLetters) of the transcript hold %s,
// chatTitleSays when those of the navigation's link to the page %s hold %s.
const (
	chatPageSays  = `(document.querySelector('#transcript')?.textContent || '').toLowerCase().replace(/[^\p{L}\p{N}]+/gu, '').includes(%s)`
	chatTitleSays = `((path, title) => [...document.querySelectorAll('nav a[href]')].some((a) => a.pathname === path && a.textContent.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, '').includes(title)))(%s, %s)`
)

// chatDoc is `dsh import chat --json`.
type chatDoc struct {
	Plan struct {
		Conversations []struct{ Conversation, Status, Title string }
		Skipped       []struct{ Conversation, Reason string }
	}
	Result struct {
		Sessions        []string
		AlreadyImported int
	}
}

// chatSession is one row of `dsh session list --json`.
type chatSession struct {
	ID        string
	CreatedAt time.Time
	Events    int64
}

func chatProgram(s *scenario.S, home string, env []string, args ...string) launcher.Program {
	return s.Program(env, append([]string{"--home", home}, args...)...)
}

// chatJSONRun runs the binary on home and decodes its JSON result into out. What it
// printed may quote the archive, so a failure tells only its exit code.
func chatJSONRun(t *testing.T, s *scenario.S, home string, env []string, out any, args ...string) time.Duration {
	t.Helper()
	h, err := launcher.Run(t, 20*time.Minute, chatProgram(s, home, env, args...))
	took := time.Since(h.Started)
	if err == nil {
		err = json.Unmarshal([]byte(h.Stdout.String()), out)
	}
	if code := h.Process.ExitCode(); err != nil || code != 0 {
		t.Fatalf("dsh %s %s exited %d after %s (result: %v)", args[0], args[1], code, took, err)
	}
	return took
}

// chatImport runs `dsh import chat` on archive; an extra of the form NAME=value
// goes into its environment, any other among its arguments.
func chatImport(t *testing.T, s *scenario.S, home, archive string, out *chatDoc, extra ...string) time.Duration {
	t.Helper()
	isEnv := func(x string) bool { return strings.Contains(x, "=") }
	env := slices.DeleteFunc(slices.Clone(extra), func(x string) bool { return !isEnv(x) })
	return chatJSONRun(t, s, home, env, out, append([]string{"import", "chat", archive, "--json"}, slices.DeleteFunc(slices.Clone(extra), isEnv)...)...)
}

func chatSessions(t *testing.T, s *scenario.S, home string) []chatSession {
	t.Helper()
	var rows []chatSession
	chatJSONRun(t, s, home, nil, &rows, "session", "list", "--json")
	slices.SortFunc(rows, func(a, b chatSession) int { return strings.Compare(a.ID, b.ID) })
	return rows
}

func chatJSON(v []string) string {
	b, _ := json.Marshal(append([]string{}, v...))
	return string(b)
}

func chatIDs(rows []chatSession) string {
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return chatJSON(ids)
}

// chatOwnerSessions counts and digests the session list of the home the owner's own
// dsh uses; the ids are the owner's business.
func chatOwnerSessions(t *testing.T, s *scenario.S) string {
	t.Helper()
	home := strings.TrimSpace(os.Getenv("DSH_HOME"))
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		home = filepath.Join(user, ".dsh")
	}
	var rows []chatSession
	if _, err := os.Stat(home); err == nil {
		rows = chatSessions(t, s, home)
	} else if !os.IsNotExist(err) {
		t.Fatalf("the owner's home: %v", err)
	}
	return fmt.Sprintf("%d sessions, sha256 %x", len(rows), sha256.Sum256([]byte(chatIDs(rows))))
}

// chatStage copies the archive to staged and returns its digest.
func chatStage(t *testing.T, archive, staged string) string {
	t.Helper()
	b, err := os.ReadFile(archive)
	if err == nil {
		err = os.WriteFile(staged, b, 0o600)
	}
	if err != nil {
		t.Fatalf("staging the archive: %v", err)
	}
	return sha256Digest(b)
}

// chatWatched runs f with a temporary directory of its own, whose variables f gets,
// and returns what f returned and the files that f created or changed in the scratch
// home, the workspace, that directory and dirs, sorted.
func chatWatched(t *testing.T, s *scenario.S, f func(tmp []string) time.Duration, dirs ...string) (time.Duration, []string) {
	t.Helper()
	tmp := s.TempDir()
	dirs = append(dirs, s.Home, s.Workspace, tmp)
	stamps := func() map[string]string {
		out := map[string]string{}
		for _, dir := range dirs {
			if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				info, err := d.Info()
				if err == nil {
					out[filepath.ToSlash(p)] = fmt.Sprint(info.Size(), info.ModTime().UnixNano())
				}
				return err
			}); err != nil {
				t.Fatalf("listing %s: %v", dir, err)
			}
		}
		return out
	}
	before := stamps()
	took := f([]string{"TMPDIR=" + tmp, "TMP=" + tmp, "TEMP=" + tmp})
	after := stamps()
	maps.DeleteFunc(after, func(p, v string) bool { return before[p] == v })
	return took, slices.Sorted(maps.Keys(after))
}

func chatUnion(a, b []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(a, b))))
}

// chatCopyDB copies the database of the home from, which no host runs on, to the
// directory to.
func chatCopyDB(t *testing.T, from, to string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(from, "dsh.db*"))
	if err != nil || len(files) == 0 {
		t.Fatalf("the home has no database: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err == nil {
			err = os.WriteFile(filepath.Join(to, filepath.Base(f)), b, 0o600)
		}
		if err != nil {
			t.Fatalf("copying the home's database: %v", err)
		}
	}
}

// chatKilled imports staged into homes with the database in fresh and kills the import, each
// time at another moment, until it dies with some conversations stored and some not.
// The sessions then listed are whole, as many events as in all, the list of the
// undisturbed import; a second run stores the rest. took is how long that one ran.
func chatKilled(t *testing.T, s *scenario.S, fresh, staged, workspace string, all []chatSession, took time.Duration) {
	t.Helper()
	low, high := time.Duration(0), took
	for range 30 {
		// A run is a few milliseconds faster or slower than the one before, so a
		// search that has closed in on a wrong moment opens again.
		if high-low < 2*time.Millisecond {
			low, high = max(0, low-20*time.Millisecond), high+20*time.Millisecond
		}
		home := temphome.New(t).Root()
		chatCopyDB(t, fresh, home)
		at := (low + high) / 2
		h := launcher.Spawn(t, chatProgram(s, home, nil, "import", "chat", staged, "--json", "--workspace", workspace))
		ended := h.Await(at)
		if ended && h.Process.ExitCode() != 0 {
			t.Fatalf("the import to be killed exited %d by itself", h.Process.ExitCode())
		}
		if err := h.Stop(); err != nil {
			t.Fatalf("killing the import: %v", err)
		}
		left := chatSessions(t, s, home)
		if ended || len(left) >= len(all) {
			high = at
			continue
		}
		if len(left) == 0 {
			low = at
			continue
		}
		t.Logf("the import killed after %s left %d of %d sessions", at, len(left), len(all))
		for _, x := range left {
			if !slices.ContainsFunc(all, func(y chatSession) bool { return x.ID == y.ID && x.Events == y.Events }) {
				t.Errorf("the killed import left session %s with %d events, not whole", x.ID, x.Events)
			}
		}
		var rest chatDoc
		chatImport(t, s, home, staged, &rest, "--workspace", workspace)
		if got := chatSessions(t, s, home); len(rest.Result.Sessions) != len(all)-len(left) || rest.Result.AlreadyImported != len(left) || chatIDs(got) != chatIDs(all) {
			t.Errorf("the run after the kill stored %d, found %d and leaves %d sessions, want %d, %d and %d",
				len(rest.Result.Sessions), rest.Result.AlreadyImported, len(got), len(all)-len(left), len(left), len(all))
		}
		return
	}
	t.Errorf("no kill, the last ones about %s after the start, hit the import with some of its %d conversations stored", high, len(all))
}

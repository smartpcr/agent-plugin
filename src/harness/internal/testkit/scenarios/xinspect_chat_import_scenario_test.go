//go:build scenario

package scenarios

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
)

// svcVendorChatExport is service:vendor-chat-export (architecture.md TEC-3).
const svcVendorChatExport = "vendor-chat-export"

// TestVendorChatExportIsImportedTwice is DH-E-XINSPECT-4
// (docs/harness/areas/x-inspector-timeline.md; Stage 9.6, batch 56.10;
// DH-D-XINSPECT-7, P-284 (6)).
//
// Given an archive the tester exported from their own account on the vendor's chat
// website, scratch homes, a real browser and the signed-in Claude Code route.
// E is the set of conversations the dry run plans to import.
//
// On scratch home 1, when (1) `dsh import chat --dry-run` runs, then the home is as
// it was; when (2) the owner imports the archive through the web form of a host with
// x.chat-import on, then the home has exactly E, with the website's titles and dates,
// and the page reports the count and the plan's skipped and omitted figures; when (3)
// three different sessions are opened, then they show the image, the search as links
// and the branch the website showed; when (4) a message is sent in one, then the model
// answers from the imported history; and when (5) `dsh import chat` imports the archive
// again, then it writes nothing and counts all of E as already imported.
//
// (6) On a new, empty home, when the host is killed while its status page shows some
// of E stored and not all, and is started again, then the home holds some whole
// sessions of E and no staging file, and a second form import stores the rest. An
// import that ended before the kill does not count: its home is recorded and deleted,
// and another new one is tried, three in all.
//
// Preflight, all before the first import: the archive (chatExport, chatChoose) and
// the browser here, the route by the batch's runner. An unset input records "dropped
// (environment unavailable: vendor-chat-export)" (D-M5-5), a bad archive "fail
// (preflight: vendor-chat-export)".
//
// Cleanup: the hosts are stopped and every home removed; the check that they are gone
// runs last. The archive is private: nothing here logs its path, or a title or a text
// of it, and the tester deletes it from the machine.
//
// Input: DSH_VENDOR_CHAT_EXPORT, the archive's path.
//
//dsh:scenario DH-E-XINSPECT-4
func TestVendorChatExportIsImportedTwice(t *testing.T) {
	scenario.Run(t, "DH-E-XINSPECT-4", scenario.Needs{Bin: true, Deadline: 90 * time.Minute}, func(s *scenario.S) {
		// Cleanups run last first, so this one runs after the removal of each home.
		var homes []string
		s.Cleanup(func() {
			for _, home := range homes {
				if _, err := os.Lstat(home); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the import home %s is still there (%v)", home, err)
					continue
				}
				t.Logf("evidence: import home removed: %s", chatJSON(filepath.ToSlash(home)))
			}
		})
		newHome := func(serves string) *chatHome {
			home := scenario.Home(s)
			homes = append(homes, home)
			return &chatHome{dir: home, Path: filepath.ToSlash(home), Serves: serves}
		}
		record := func(h *chatHome) { t.Logf("evidence: import home: %s", chatJSON(h)) }

		archive, err := filepath.Abs(m5Input(t, svcVendorChatExport, "DSH_VENDOR_CHAT_EXPORT", "a ZIP exported from the vendor's chat website"))
		m5Preflight(t, svcVendorChatExport, err)
		export, listed, err := chatExport(archive)
		m5Preflight(t, svcVendorChatExport, err)
		digest := chatDigest(t, archive)
		owner := chatOwnerSessions(t, s)
		t.Logf("evidence: owner session list before: %s", owner)

		// (1)
		one := newHome("steps 1-5")
		env, written := chatWatch(t, s, one.dir)
		before := homeListing(t, one.dir)
		var dry chatDoc
		m5Preflight(t, svcVendorChatExport, chatImport(t, s, one.dir, archive, &dry, nil, "--dry-run"))
		if got := homeListing(t, one.dir); got != before {
			t.Fatalf("the dry run changed the home from %q to %q", before, got)
		}
		plan, e := dry.Plan, dry.Plan.expected()
		if len(e) != len(plan.Conversations) {
			t.Fatalf("the dry run on an empty home plans %d conversations and imports %d of them", len(plan.Conversations), len(e))
		}
		choice, err := chatChoose(plan, export, listed)
		m5Preflight(t, svcVendorChatExport, err)
		drive := m5Chromium(t, s)
		model := claudeCodeRoute.model(t)
		entries, want := chatSessionsOf(e)
		t.Logf("evidence: conversations to import: %s", chatJSON(entries))
		t.Logf("evidence: conversations skipped: %s", chatJSON(append([]chatSkip{}, plan.Skipped...)))
		t.Logf("evidence: conversations left out by the limit: %d", plan.OmittedByLimit)
		t.Logf("evidence: conversations opened: %s", chatJSON(choice))

		// (2)
		one.BeforeFirst = chatIDs(chatSessions(t, s, one.dir))
		web := chatWeb(t, s, drive, model, one.dir, env)
		workspace := web.workspace(t, s.Workspace)
		web.submit(t, archive, workspace)
		first := web.result(t)
		written() // with what the host removes when it stops
		first.check(t, "the first import", plan, want, 0)
		all := chatSessions(t, s, one.dir)
		one.AfterFirst = chatIDs(all)
		if len(one.BeforeFirst) != 0 || !slices.Equal(one.AfterFirst, want) {
			t.Fatalf("the list went from %d to %d sessions, which are not those of the %d conversations to import", len(one.BeforeFirst), len(all), len(e))
		}
		titles := chatTitles(t, s, one.dir, want)
		planned, imported := map[string]chatPlanned{}, map[string]chatConversation{} // by conversation
		for _, c := range e {
			id := c.session()
			planned[c.Conversation], imported[c.Conversation] = c, export[c.Conversation]
			at := slices.IndexFunc(all, func(x chatSession) bool { return x.ID == id })
			x := export[c.Conversation]
			if !x.Times[all[at].CreatedAt.UnixMilli()] {
				t.Errorf("session %s has the date %s, which no message of conversation %s has", id, all[at].CreatedAt, c.Conversation)
			}
			if !x.titled(titles[id]) {
				t.Errorf("session %s stores conversation %s under another title than the website gives it", id, c.Conversation)
			}
			if !x.titled(c.Title) {
				t.Errorf("the plan gives conversation %s another title than the website does", c.Conversation)
			}
		}

		// (3)
		open := func(id, what string) chatConversation {
			sid := planned[id].session()
			drive.openSession(t, web.origin, sid)
			web.await(t, "the title of the conversation with "+what, fmt.Sprintf(chatTitleSays, jsString("/sessions/"+sid), jsString(chatLetters(titles[sid]))))
			return export[id]
		}
		open(choice.Image, "an image")
		web.awaitDrawn(t, "the image", `(() => { const i = document.querySelector('#transcript img.fa-thumb'); i?.scrollIntoView(); return i?.complete && i.naturalWidth > 0; })()`)
		c := open(choice.Search, "a web search")
		web.awaitDrawn(t, "the search as a link", fmt.Sprintf(
			`[...document.querySelectorAll('#transcript .t-assistant a[href]')].some((a) => a.href === new URL(%s).href)`, jsString(c.Link)))
		c = open(choice.Regenerated, "a regenerated reply")
		p := planned[c.ID]
		log := chatLog(t, storedHistory(t, s, one.dir, p.session()))
		if at := c.shownAt(p, log); at >= 0 {
			web.awaitDrawn(t, "the regenerated reply the website shows", fmt.Sprintf(chatReplySays, at, jsString(chatRun(c.ShownText))))
		}
		for _, fault := range c.branchFaults(p, log, uisetEval[[]int64](t, drive.active(t), chatReplies)) {
			t.Errorf("session %s: %s", p.session(), fault)
		}

		// (4) The answer holds words only the imported history has, so it is compared,
		// never logged.
		asked := chatAsked(imported)
		answer, client := web.ask(t, s, planned[asked.ID].session(), model, asked.prompt())
		if !asked.repeated(answer) {
			t.Errorf("the model's answer of %d bytes does not repeat what the imported conversation begins with", len(answer))
		}
		t.Logf("evidence: versions: Claude Code %s; Chromium %s", client, s19Version(t, drive.active(t)))
		written()
		web.leave(t)
		web.stop()

		// (5)
		rows := chatSessions(t, s, one.dir)
		one.BeforeSecond = chatIDs(rows)
		var second chatDoc
		if err := chatImport(t, s, one.dir, archive, &second, env, "--workspace", workspace); err != nil {
			t.Fatalf("the second import: %v", err)
		}
		one.Written = written()
		last := chatSessions(t, s, one.dir)
		one.AfterSecond, one.Outcome = chatIDs(last), chatCounted
		record(one)
		if r := second.Result; len(r.Sessions) != 0 || r.AlreadyImported != len(e) || !slices.Equal(r.Skipped, plan.Skipped) || r.OmittedByLimit != plan.OmittedByLimit {
			t.Errorf("the second import reports %d sessions, %d already imported, %d skipped and %d omitted; want 0, %d and the plan's %d and %d",
				len(r.Sessions), r.AlreadyImported, len(r.Skipped), r.OmittedByLimit, len(e), len(plan.Skipped), plan.OmittedByLimit)
		}
		if !slices.Equal(last, rows) {
			t.Errorf("the second import changed the %d sessions or their events", len(rows))
		}

		// (6)
		for n := 1; ; n++ {
			if n > chatTries {
				scenario.Cause(t, chatEnded)
				t.Fatal(chatEnded)
			}
			try := newHome(fmt.Sprintf("try %d", n))
			chatKilled(t, s, drive, model, try, archive, plan, want, all)
			record(try)
			if try.Outcome == chatCounted {
				break
			}
		}

		if chatDigest(t, archive) != digest {
			t.Errorf("the archive changed during the run")
		}
		after := chatOwnerSessions(t, s)
		t.Logf("evidence: owner session list after: %s", after)
		if after != owner {
			t.Errorf("the owner's session list changed from %s to %s", owner, after)
		}
	})
}

// The outcomes of an import home (P-284 (6)), and how many homes step (6) may try.
const (
	chatCounted = "counted"
	chatNoKill  = "ended before the kill"
	chatEnded   = "the import " + chatNoKill
	chatTries   = 3
)

// chatHome is the record's entry of an import home. Its lists are session ids, AfterFirst
// of a killed import taken between the kill and the restart, as is Staging, what the
// staging folder held.
type chatHome struct {
	dir          string
	Path         string   `json:"path"`
	Serves       string   `json:"serves"`
	Outcome      string   `json:"outcome"`
	Written      []string `json:"written"`
	Staging      []string `json:"staging,omitempty"`
	BeforeFirst  []string `json:"beforeFirst"`
	AfterFirst   []string `json:"afterFirst,omitempty"`
	AfterRestart []string `json:"afterRestart,omitempty"`
	BeforeSecond []string `json:"beforeSecond,omitempty"`
	AfterSecond  []string `json:"afterSecond,omitempty"`
}

// chatReplySays is true when the letters (chatLetters) of the reply at seq %d of the
// transcript hold %s and it shows something, chatTitleSays when those of the
// navigation's link to the page %s hold %s. chatReplies is the seqs of the replies.
const (
	chatReplySays = `((seq, text) => { const said = document.querySelector('#transcript article[data-seq="' + seq + '"] .t-assistant')?.textContent.trim();
  return !!said && said.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, '').includes(text); })(%d, %s)`
	chatReplies   = `[...document.querySelectorAll('#transcript article:has(.t-assistant)')].map((a) => Number(a.dataset.seq))`
	chatTitleSays = `((path, title) => [...document.querySelectorAll('nav a[href]')].some((a) => a.pathname === path && a.textContent.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, '').includes(title)))(%s, %s)`
)

// chatDoc is `dsh import chat --json`.
type chatDoc struct {
	Plan   chatPlan
	Result struct {
		Sessions        []string
		Skipped         []chatSkip
		OmittedByLimit  int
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
func chatJSONRun(t *testing.T, s *scenario.S, home string, env []string, out any, args ...string) error {
	t.Helper()
	h, err := launcher.Run(t, chatImportWithin, chatProgram(s, home, env, args...))
	if err == nil {
		err = json.Unmarshal([]byte(h.Stdout.String()), out)
	}
	if code := h.Process.ExitCode(); err != nil || code != 0 {
		return fmt.Errorf("dsh %s %s exited %d (result: %v)", args[0], args[1], code, err)
	}
	return nil
}

// chatImport runs `dsh import chat` on archive.
func chatImport(t *testing.T, s *scenario.S, home, archive string, out *chatDoc, env []string, extra ...string) error {
	t.Helper()
	return chatJSONRun(t, s, home, env, out, append([]string{"import", "chat", archive, "--json"}, extra...)...)
}

func chatSessions(t *testing.T, s *scenario.S, home string) []chatSession {
	t.Helper()
	var rows []chatSession
	if err := chatJSONRun(t, s, home, nil, &rows, "session", "list", "--json"); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(rows, func(a, b chatSession) int { return strings.Compare(a.ID, b.ID) })
	return rows
}

func chatJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// chatIDs is the ids of rows, sorted as they are; never nil.
func chatIDs(rows []chatSession) []string {
	ids := []string{}
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return ids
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
	return fmt.Sprintf("%d sessions, sha256 %x", len(rows), sha256.Sum256([]byte(chatJSON(chatIDs(rows)))))
}

// chatDigest is the digest of the archive, which a failure does not name.
func chatDigest(t *testing.T, archive string) string {
	t.Helper()
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal("the archive does not open")
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal("the archive does not read")
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// chatWatch returns the variables of a temporary directory inside home, so that what a
// host keeps there goes with the home, and a function that lists, sorted, the files
// created or changed since chatWatch in home, the scenario's own unused home and the
// workspace. A call also lists what the calls before it found, so one made while a host
// runs keeps the files that the host removes later.
func chatWatch(t *testing.T, s *scenario.S, home string) (env []string, written func() []string) {
	t.Helper()
	tmp := filepath.Join(home, "scenario-tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	stamps := func() map[string]string {
		out := map[string]string{}
		for _, dir := range []string{home, s.Home, s.Workspace} {
			if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
				// A running host removes files while they are listed.
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				if err != nil || d.IsDir() {
					return err
				}
				info, err := d.Info()
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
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
	before, found := stamps(), map[string]bool{}
	return []string{"TMPDIR=" + tmp, "TMP=" + tmp, "TEMP=" + tmp}, func() []string {
		for p, v := range stamps() {
			if before[p] != v {
				found[p] = true
			}
		}
		return slices.Sorted(maps.Keys(found))
	}
}

// chatWatched runs f with the variables of chatWatch and lists what was written meanwhile.
func chatWatched(t *testing.T, s *scenario.S, home string, f func(env []string)) []string {
	t.Helper()
	env, written := chatWatch(t, s, home)
	f(env)
	return written()
}

func chatUnion(a, b []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(a, b))))
}

// chatKilled is one try of step (6) on the new home try, whose entry it completes: a
// form import whose host is killed part-way, the restart, and the import of the rest.
// want is the sessions of E and all their list after the undisturbed import, whose
// sessions have the same ids.
func chatKilled(t *testing.T, s *scenario.S, c *chromium, model string, try *chatHome, archive string, plan chatPlan, want []string, all []chatSession) {
	t.Helper()
	try.BeforeFirst = chatIDs(chatSessions(t, s, try.dir))
	staged := func() []string {
		entries, err := os.ReadDir(filepath.Join(try.dir, "chat-import-staging"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("listing the staging folder: %v", err)
		}
		var out []string
		for _, e := range entries {
			out = append(out, filepath.ToSlash(filepath.Join(try.dir, "chat-import-staging", e.Name())))
		}
		return out
	}
	try.Written = chatWatched(t, s, try.dir, func(env []string) {
		web := chatWeb(t, s, c, model, try.dir, env)
		workspace := web.workspace(t, s.Workspace)
		web.submit(t, archive, workspace)
		partly, err := web.moved(t).partly(len(want))
		if err != nil {
			t.Fatal(err)
		}
		if !partly {
			web.result(t).check(t, "the import that ended before the kill", plan, want, 0)
			web.leave(t)
			web.stop()
			try.Outcome, try.AfterFirst = chatNoKill, chatIDs(chatSessions(t, s, try.dir))
			return
		}
		web.kill(t)
		try.Staging = staged()
		web.leave(t)
		killed := chatSessions(t, s, try.dir)
		try.AfterFirst = chatIDs(killed)
		if slices.Equal(try.AfterFirst, want) {
			try.Outcome = chatNoKill
			return
		}
		if len(killed) == 0 || len(killed) >= len(all) {
			t.Fatalf("the killed import left %d of %d sessions, want some and not all", len(killed), len(all))
		}
		for _, x := range killed {
			if !slices.Contains(all, x) {
				t.Errorf("the killed import left session %s with %d events, not whole", x.ID, x.Events)
			}
		}
		if len(try.Staging) != 1 {
			t.Errorf("the killed import left %d staging files, want its own", len(try.Staging))
		}

		web = chatWeb(t, s, c, model, try.dir, env)
		left := chatSessions(t, s, try.dir)
		try.AfterRestart = chatIDs(left)
		if !slices.Equal(left, killed) {
			t.Errorf("the restart changed the %d sessions of the killed import, or their events, to %d", len(killed), len(left))
		}
		if got := staged(); len(got) != 0 {
			t.Errorf("the restarted host left %d staging files", len(got))
		}
		try.BeforeSecond = try.AfterRestart
		web.submit(t, archive, workspace)
		rest := web.result(t)
		rest.check(t, "the import after the kill", plan, slices.DeleteFunc(slices.Clone(want), func(id string) bool { return slices.Contains(try.AfterRestart, id) }), len(left))
		got := chatSessions(t, s, try.dir)
		try.AfterSecond = chatIDs(got)
		if !slices.Equal(got, all) {
			t.Errorf("the import after the kill leaves %d sessions, not the %d of an undisturbed import", len(got), len(all))
		}
		if got := staged(); len(got) != 0 {
			t.Errorf("the import after the kill left %d staging files", len(got))
		}
		try.Outcome = chatCounted
		web.leave(t)
		web.stop()
	})
	try.Written = chatUnion(try.Written, try.Staging)
	if try.Outcome == chatNoKill {
		if !uisetPoll(t, 10*time.Second, func() bool { return os.RemoveAll(try.dir) == nil }) {
			t.Fatalf("the home of %s was not deleted", try.Serves)
		}
	}
}

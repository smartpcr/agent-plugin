//go:build e2e

package e2e

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	homepkg "github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// The e2e suite of Stage 9.6 (DH-S-56, P-284). It runs DH-E-XINSPECT-4 itself, always on
// a generated export and the committed Claude Code stand-in (internal/testkit/claudestandin).
// It never reads DSH_VENDOR_CHAT_EXPORT, a person's private chats: only the operator's
// guarded batch 56.10 does. So it gives the scenario no result, which the committed
// "dropped" row says.

const (
	cgrName    = "inspector_timeline_recall_and_chat_import_chat_import_guarded_rehearsal"
	cgrMerge   = "51877a6a9" // the stage's squash commit
	cgrID      = "DH-E-XINSPECT-4"
	cgrTest    = "TestVendorChatExportIsImportedTwice"
	cgrReader  = "TestImportRecordOfDHS56"
	cgrInput   = "DSH_VENDOR_CHAT_EXPORT" // the scenario's input, which the suite sets and never reads
	cgrDecoy   = "named-by-the-host"      // the export the suite's own environment names, which no run may take
	cgrKit     = "src/harness/internal/testkit/scenarios"
	cgrGolden  = "tools/harness-gate/guarded/testdata/DH-S-56-guarded-wsl.golden"
	cgrPartly  = `return p.State != "done" && p.Done > 0 && p.Done < n, nil`
	cgrFillers = 1005 // with the three chosen ones, more than the 1,000 conversations one import stores
)

// cgrChecks are the claims a passed run proves without a line of evidence: each text must
// be in the scenario's source, so that a check taken out of it fails here.
var cgrChecks = map[string]string{
	"the form of a host with x.chat-import on":           "web.submit(t, archive, workspace)\n\t\tfirst := web.result(t)",
	"the page's report held to the plan":                 `first.check(t, "the first import", plan, want, 0)`,
	"the command reporting all of E as already imported": "len(r.Sessions) != 0 || r.AlreadyImported != len(e) || !slices.Equal(r.Skipped, plan.Skipped) || r.OmittedByLimit != plan.OmittedByLimit",
	"the kill while the page shows some of E":            "web.moved(t).partly(len(want))",
	"no half-written session":                            "if !slices.Contains(all, x) {\n\t\t\t\tt.Errorf(\"the killed import left session %s with %d events, not whole\"",
	"the empty staging folder after the restart":         `t.Errorf("the restarted host left %d staging files", len(got))`,
}

// cgrChoice is added to the scenarios' package by a build overlay: it runs the
// preflight's own choice on the feature's plans.
const cgrChoice = `//go:build scenario

package scenarios

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestE2ECgrChoice(t *testing.T) {
	var plans []struct {
		Plan    string
		Has     [][2]string
		Skipped string
	}
	if err := json.Unmarshal([]byte(os.Getenv("CGR_PLANS")), &plans); err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		var plan chatPlan
		export := map[string]chatConversation{}
		for _, h := range p.Has {
			c := chatConversation{ID: h[0], Image: strings.Contains(h[1], "i")}
			if strings.Contains(h[1], "s") {
				c.Link = "https://tides.example/"
			}
			if strings.Contains(h[1], "r") {
				c.Shown, c.ShownText = 3, "shown"
			}
			export[c.ID] = c
			if c.ID == p.Skipped {
				plan.Skipped = append(plan.Skipped, chatSkip{c.ID, "chatimport/malformed"})
				continue
			}
			planned := chatPlanned{Conversation: c.ID, Status: "import"}
			if c.Image {
				planned.Images = 1
			}
			plan.Conversations = append(plan.Conversations, planned)
		}
		answer := ""
		if got, err := chatChoose(plan, export, len(p.Has)); err != nil {
			answer = "refused: " + err.Error()
		} else {
			answer = "image " + got.Image + ", search " + got.Search + ", reply " + got.Regenerated
		}
		t.Logf("choice: %s => %s", p.Plan, answer)
	}
}
`

// cgrJudge is added to package guarded by go test -overlay: the gate's own reading of
// the listings of the run in CGR_RUN.
const cgrJudge = `package guarded

import (
	"os"
	"strings"
	"testing"
)

func TestE2ECgrJudge(t *testing.T) {
	out, err := os.ReadFile(os.Getenv("CGR_RUN"))
	if err != nil {
		t.Fatal(err)
	}
	const id, test = "DH-E-XINSPECT-4", "TestVendorChatExportIsImportedTwice"
	var lines []string
	for l := range strings.Lines(strings.ReplaceAll(string(out), "\r\n", "\n")) {
		if _, ev, ok := strings.Cut(strings.TrimRight(l, "\n"), ": evidence: "); ok {
			lines = append(lines, test+": "+ev)
		}
	}
	for _, f := range Batches["56.10"].MissingListings(id, test, lines) {
		t.Errorf("fault: %s", f)
	}
	t.Logf("judged %d lines", len(lines))
}
`

// ---- the stand-ins -----------------------------------------------------------------

// cgrTalk is one conversation of a generated export. has holds i for an image, s for a
// web search and r for a regenerated reply; a broken one is cut off, so it does not read.
type cgrTalk struct {
	id, has string
	broken  bool
}

type cgrMap = map[string]any

func (c cgrTalk) json(at time.Time) []byte {
	say := func(kind, text string) cgrMap { return cgrMap{"type": kind, "content": text} }
	msg := func(id int, parent any, role string, frags ...cgrMap) cgrMap {
		return cgrMap{"id": id, "parent_id": parent, "role": role, "status": "FINISHED", "inserted_at": at.Add(time.Duration(id) * time.Second).Format(time.RFC3339), "fragments": frags}
	}
	ask := []cgrMap{say("REQUEST", "What did the keeper of lamp "+c.id+" write down that night?")}
	if strings.Contains(c.has, "i") {
		ask = append(ask, cgrMap{"type": "FILE", "files": []cgrMap{{"id": "f1", "file_name": "dot.png", "file_size": 69, "is_image": true, "export_path": "chat_sessions/" + c.id + "_files/f1_dot.png"}}})
	}
	var reply []cgrMap
	if strings.Contains(c.has, "s") {
		reply = append(reply, cgrMap{"type": "TOOL_SEARCH", "queries": []string{"lamp log"}, "status": "FINISHED",
			"results": []cgrMap{{"url": "https://lamps.example/" + c.id, "title": "Lamp log", "snippet": "The night's entries"}}})
	}
	msgs, last := []cgrMap{msg(1, nil, "USER", ask...)}, 2
	if strings.Contains(c.has, "r") {
		msgs, last = append(msgs, msg(2, 1, "ASSISTANT", say("RESPONSE", "An earlier answer about "+c.id+", regenerated."))), 3
	}
	msgs = append(msgs, msg(last, 1, "ASSISTANT", append(reply, say("RESPONSE", "The keeper of "+c.id+" wrote: wind north-west, lamp trimmed twice."))...))
	b, _ := json.Marshal(cgrMap{"id": c.id, "title": "Lamp " + c.id, "current_message_id": last, "inserted_at": at.Format(time.RFC3339), "messages": msgs})
	if c.broken {
		b = b[:len(b)-1]
	}
	return b
}

// export writes the archive of talks, the most recently changed first, and returns its path.
func (s *cgrState) export(name string, talks ...cgrTalk) string {
	file := filepath.Join(pcgTmp, name+".zip")
	if _, err := os.Stat(file); err == nil {
		return file
	}
	f, err := os.Create(file)
	s.must(err)
	defer f.Close()
	z := zip.NewWriter(f)
	put := func(name string, b []byte) {
		w, err := z.Create(name)
		s.must(err)
		_, err = w.Write(b)
		s.must(err)
	}
	dot, err := os.ReadFile(filepath.Join(pcgRoot, "src/harness/internal/x/chatimport/testdata/export/chat_sessions/conv-files_files/f1_dot.png"))
	s.must(err)
	index, newest := []cgrMap{}, time.Date(2025, 3, 1, 9, 0, 0, 0, time.UTC)
	for i, c := range talks {
		at := newest.Add(-time.Duration(i) * time.Hour)
		put("chat_sessions/"+c.id+".json", c.json(at))
		if strings.Contains(c.has, "i") {
			put("chat_sessions/"+c.id+"_files/f1_dot.png", dot)
		}
		index = append(index, cgrMap{"id": c.id, "inserted_at": at.Format(time.RFC3339), "updated_at": at.Add(time.Minute).Format(time.RFC3339)})
	}
	b, err := json.Marshal(index)
	s.must(err)
	put("chat_session_index.json", b)
	put("manifest.json", []byte(`{"export_format_version": 3}`))
	s.must(z.Close())
	return file
}

// small is an export whose three choices exist.
func (s *cgrState) small() string {
	return s.export("small", cgrTalk{id: "conv-image", has: "i"}, cgrTalk{id: "conv-search", has: "s"}, cgrTalk{id: "conv-again", has: "r"}, cgrTalk{id: "conv-plain"})
}

// cgrThinks is how long the stand-in takes to answer the imported conversation.
const cgrThinks = 6 * time.Second

// cgrBlock is a user's turn of the conversation the route hands its client.
var cgrBlock = regexp.MustCompile(`(?s)<user>\s*(.*?)\s*</user>`)

// cgrClaude answers the Claude Code stand-in. It knows nothing of the export: asked to
// repeat the first message, it returns the first one the route handed it.
func cgrClaude(t testing.TB) *httptest.Server {
	lines := func(name string) []string {
		b, err := os.ReadFile(filepath.Join(pcgRoot, "src/harness/internal/llm/provider/claudecode/testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.SplitAfter(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")[1:] // without the fixture's note
	}
	text, out := lines("text.jsonl"), lines("signed-out.jsonl")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/signed-out" {
			_, _ = io.WriteString(w, strings.Join(out, ""))
			return
		}
		var run struct{ Stdin string }
		if err := json.NewDecoder(r.Body).Decode(&run); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answer := "I have no earlier message."
		if m := cgrBlock.FindStringSubmatch(run.Stdin); m != nil && strings.Contains(run.Stdin, "Repeat the first message") {
			answer = m[1]
			cgrAsked.Add(1)
			// A model takes seconds. An answer at once ends the turn while the browser is
			// still on its way to the page that Send leads to.
			time.Sleep(cgrThinks)
		} else if strings.Contains(run.Stdin, "the word ready") {
			answer = "ready"
		}
		said, _ := json.Marshal(answer)
		for _, l := range text {
			if strings.Contains(l, `"text":" there."`) {
				continue
			}
			l = strings.ReplaceAll(strings.ReplaceAll(l, `"Hello there."`, string(said)), `"Hello"`, string(said))
			_, _ = io.WriteString(w, l)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// ---- the runs ----------------------------------------------------------------------

type cgrHome struct {
	Path, Serves, Outcome                                            string
	Written, Staging                                                 []string
	BeforeFirst, AfterFirst, AfterRestart, BeforeSecond, AfterSecond []string
}

type cgrSkip struct{ Conversation, Reason string }

type cgrState struct {
	pcgState
	archive string // the export under test
	plans   []cgrPlan
	ends    map[string]*pcgRun
	homes   []cgrHome
	gone    []string
}

var (
	cgrServer *httptest.Server
	cgrAsked  atomic.Int64 // how often the stand-in was asked about an imported conversation
	cgrOwner  string       // the home that stands for the owner's own
)

func (s *cgrState) given() {
	s.export(cgrDecoy, cgrTalk{id: cgrDecoy + "-1", has: "i"}, cgrTalk{id: cgrDecoy + "-2", has: "s"}, cgrTalk{id: cgrDecoy + "-3", has: "r"})
	talks := []cgrTalk{{id: "conv-image", has: "i"}, {id: "conv-search", has: "s"}, {id: "conv-again", has: "r"}, {id: "conv-broken", broken: true}}
	for i := range cgrFillers {
		talks = append(talks, cgrTalk{id: fmt.Sprintf("conv-%04d", i)})
	}
	s.archive = s.export("large", talks...)
	s.tb.Logf("a generated export of %d conversations stands in for service:vendor-chat-export and claudestandin for Claude Code", len(talks))
}

// kit builds the scenarios' tests once with files in the place of, or beside, the package's.
func (s *cgrState) kit(name string, files map[string]string) string {
	if pcgBins[name] == "" {
		out := filepath.Join(pcgTmp, name+".test.exe")
		_, err := s.run(5*time.Minute, "go", "-C", "src/harness", "test", "-c", "-tags", "scenario", "-overlay="+s.overlay(name, cgrKit, files), "-o", out, "./internal/testkit/scenarios")
		s.must(err)
		pcgBins[name] = out
	}
	return pcgBins[name]
}

func (s *cgrState) scenarioKit() string {
	return s.kit("cgr-kit", map[string]string{"zz_e2e_cgr_test.go": cgrChoice})
}

func (s *cgrState) overlay(name, dir string, files map[string]string) string {
	at := map[string]string{}
	for file, text := range files {
		probe := filepath.Join(pcgTmp, name+"-"+file)
		s.must(os.WriteFile(probe, []byte(text), 0o600))
		abs, err := filepath.Abs(filepath.Join(pcgRoot, filepath.FromSlash(dir), file))
		s.must(err)
		at[abs] = probe
	}
	b, err := json.Marshal(cgrMap{"Replace": at})
	s.must(err)
	overlay := filepath.Join(pcgTmp, name+"-overlay.json")
	s.must(os.WriteFile(overlay, b, 0o600))
	return overlay
}

// env is the environment of a run of the scenarios: the stand-in client, the suite's own
// "owner" home and no export but one that set names.
func (s *cgrState) env(set ...string) []string {
	set = append([]string{"DSH_BIN=" + s.build("dsh", "src/harness", "./cmd/dsh"), "DSH_REQUIRE_SCENARIOS=" + cgrID,
		"DSH_SCENARIO_ROUTES=claude-code", "DSH_SCENARIO_CLAUDE_CODE_MODEL=sonnet",
		`DSH_SCENARIO_PREFLIGHT_LAYER=[{insert: [{id: route, name: "llm.{route}"}, {id: human.secrets, name: human.secrets}]}]`,
		"DSH_SCENARIO_PREFLIGHT_PROMPT=Reply with the word ready and use no tool."}, set...)
	has := func(name string) bool {
		return slices.ContainsFunc(set, func(kv string) bool { n, _, _ := strings.Cut(kv, "="); return strings.EqualFold(n, name) })
	}
	if !has("DSH_BROWSER") {
		set = append(set, "DSH_BROWSER="+s.chrome().Path)
	}
	client := s.build("claude", "src/harness", "./internal/testkit/claudestandin")
	set = append(set, "PATH="+filepath.Dir(client)+string(os.PathListSeparator)+os.Getenv("PATH"), "DSH_HOME="+s.owner())
	if !has("CLAUDESTANDIN_URL") {
		set = append(set, "CLAUDESTANDIN_URL="+cgrServer.URL)
	}
	env := slices.DeleteFunc(ldrGoEnv(), func(kv string) bool {
		n, _, _ := strings.Cut(kv, "=")
		return has(n) || strings.EqualFold(n, cgrInput)
	})
	return append(env, set...)
}

// owner is a home with sessions of its own, so that an unchanged list of it says something.
func (s *cgrState) owner() string {
	if cgrOwner == "" {
		home := filepath.Join(pcgTmp, "owner")
		ctx, folder := context.Background(), filepath.Join(pcgTmp, "owner-work")
		s.must(os.Mkdir(folder, 0o700))
		s.must(homepkg.Ensure(homepkg.New(home)))
		st, err := sqlite.OpenHome(ctx, homepkg.New(home))
		s.must(err)
		defer st.Close(ctx)
		reg, err := workspace.Open(ctx, st)
		s.must(err)
		ws, err := reg.Add(ctx, folder)
		s.must(err)
		s.must(st.Close(ctx))
		_, err = s.run(2*time.Minute, pcgBins["dsh"], "--home", home, "import", "chat", s.small(), "--workspace", ws.ID, "--json")
		s.must(err)
		cgrOwner = home
	}
	return cgrOwner
}

// runKit runs the tests of a built kit once per suite under key.
func (s *cgrState) runKit(key, bin, run string, limit time.Duration, env []string) {
	if pcgRuns[key] == nil {
		at := time.Now()
		code, so, se, err := ldrExec(limit+time.Minute, filepath.Join(pcgRoot, filepath.FromSlash(cgrKit)), env, bin,
			"-test.v", "-test.count=1", "-test.timeout="+limit.String(), "-test.run="+run)
		s.must(err)
		pcgRuns[key] = &pcgRun{code, so + se}
		s.tb.Logf("%s: exit %d after %.0fs", key, code, time.Since(at).Seconds())
	} else {
		s.tb.Logf("%s: the run an earlier scenario of this suite made", key)
	}
	s.last = pcgRuns[key]
}

// passed requires one PASS line of each test in a run that exits 0 and skips nothing.
func (s *cgrState) passed(tests ...string) {
	for _, test := range tests {
		n := len(s.lines(`^\s*(--- PASS: ` + regexp.QuoteMeta(strings.ReplaceAll(test, " ", "_")) + ` \()`))
		if s.last.code != 0 || n != 1 || strings.Contains(s.last.out, "--- SKIP:") {
			s.tb.Fatalf("exit %d with %d PASS lines of %s, want exit 0, one line and no skip:\n%s", s.last.code, n, test, fsdTail(s.last.out, 40))
		}
	}
}

func (s *cgrState) preflights() {
	s.chrome()
	s.runKit("route preflight", s.scenarioKit(), "^TestSignedInRoutePreflight$", 6*time.Minute, s.env())
	s.passed("TestSignedInRoutePreflight")
}

func (s *cgrState) rehearse() {
	s.runKit(cgrID, s.scenarioKit(), "^"+cgrTest+"$", 12*time.Minute, s.env(cgrInput+"="+s.archive))
}

func (s *cgrState) passedHere() {
	s.onlyPassed(cgrTest)
	s.reportRows(cgrID)
	s.homes, s.gone = s.listings()
}

// ownServices requires that the run took nothing of this host's: not the export its
// environment names, not its Claude Code and not its owner's home.
func (s *cgrState) ownServices() {
	for key, r := range pcgRuns {
		s.need(!strings.Contains(r.out, cgrDecoy), "%s took the export that the environment names", key)
	}
	s.need(cgrAsked.Load() > 0, "the stand-in was never asked about the imported conversation")
	s.need(len(s.lines(`: evidence: owner session list before: (4 sessions), `)) == 1, "the owner's home is not the suite's, which has 4 sessions")
}

// evidence decodes the one listing of the last run under name.
func (s *cgrState) evidence(name string, into any) {
	got := s.lines(`: evidence: ` + regexp.QuoteMeta(name) + `: (.*)$`)
	if len(got) != 1 {
		s.tb.Fatalf("%d listings of %q, want one:\n%s", len(got), name, fsdTail(s.last.out, 40))
	}
	s.must(json.Unmarshal([]byte(got[0]), into))
}

func (s *cgrState) listings() (homes []cgrHome, gone []string) {
	for _, l := range s.lines(`: evidence: import home: (.*)$`) {
		var h cgrHome
		s.must(json.Unmarshal([]byte(l), &h))
		homes = append(homes, h)
	}
	for _, l := range s.lines(`: evidence: import home removed: (.*)$`) {
		var p string
		s.must(json.Unmarshal([]byte(l), &p))
		gone = append(gone, p)
	}
	return homes, gone
}

// planned is E as the run listed it: the conversations, and their sessions, each sorted.
func (s *cgrState) planned() (ids, sessions []string) {
	var e []struct{ Conversation, Session string }
	s.evidence("conversations to import", &e)
	for _, c := range e {
		ids, sessions = append(ids, c.Conversation), append(sessions, c.Session)
	}
	slices.Sort(ids)
	slices.Sort(sessions)
	return ids, sessions
}

func (s *cgrState) dryRun() {
	code, out, _, err := ldrExec(5*time.Minute, pcgTmp, s.env(), pcgBins["dsh"], "--home", filepath.Join(pcgTmp, "dry"), "import", "chat", s.archive, "--dry-run", "--json")
	s.must(err)
	var doc struct {
		Plan struct {
			Conversations  []struct{ Conversation, Status string }
			Skipped        []cgrSkip
			OmittedByLimit int
		}
	}
	if code != 0 || json.Unmarshal([]byte(out), &doc) != nil {
		s.tb.Fatalf("the dry run exits %d, want 0 and a plan", code)
	}
	var want []string
	for _, c := range doc.Plan.Conversations {
		if c.Status == "import" {
			want = append(want, c.Conversation)
		}
	}
	slices.Sort(want)
	ids, _ := s.planned()
	s.need(len(want) >= 3 && slices.Equal(ids, want), "the run's E has %d conversations, the dry run marks %d", len(ids), len(want))
	var skipped []cgrSkip
	s.evidence("conversations skipped", &skipped)
	var omitted int
	s.evidence("conversations left out by the limit", &omitted)
	s.need(slices.Equal(skipped, doc.Plan.Skipped) && omitted == doc.Plan.OmittedByLimit, "the run has %d skipped and %d omitted, the dry run %d and %d",
		len(skipped), omitted, len(doc.Plan.Skipped), doc.Plan.OmittedByLimit)
	s.need(len(skipped) > 0 && omitted > 0, "the generated export gives %d skipped and %d omitted, want some of each", len(skipped), omitted)
	s.tb.Logf("E has %d conversations; %d skipped, %d omitted", len(ids), len(skipped), omitted)
}

func (s *cgrState) importedOnce() {
	_, all := s.planned()
	if len(s.homes) == 0 {
		s.tb.Fatal("no import home is listed")
	}
	h := s.homes[0]
	s.need(h.Serves == "steps 1-5" && h.BeforeFirst != nil && len(h.BeforeFirst) == 0, "the first home serves %q and began with %d sessions", h.Serves, len(h.BeforeFirst))
	s.need(slices.Equal(h.AfterFirst, all), "the form's import stored %d sessions, want the %d of E", len(h.AfterFirst), len(all))
	s.need(slices.Equal(h.BeforeSecond, all) && slices.Equal(h.AfterSecond, all), "the command's import left %d sessions, want the same %d", len(h.AfterSecond), len(all))
}

func (s *cgrState) covered(list string) {
	var src string
	for _, f := range []string{"xinspect_chat_import_scenario_test.go", "xinspect_chat_export_test.go"} {
		b, err := os.ReadFile(filepath.Join(pcgRoot, filepath.FromSlash(cgrKit), f))
		s.must(err)
		src += strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	for name := range strings.SplitSeq(list, ", ") {
		text, ok := cgrChecks[name]
		s.need(ok && strings.Contains(src, text), "the scenario no longer checks %s", name)
	}
}

// proved reads the checks' own tests and leaves the scenario's run the last one.
func (s *cgrState) proved(test string) {
	main := s.last
	s.runKit("checks", s.scenarioKit(), "^(TestChatSessionsAreKnownByConversation|TestChatKillTrigger)$", 3*time.Minute, s.env())
	s.passed(test)
	s.last = main
}

func (s *cgrState) opened() {
	var c struct{ Image, Search, Regenerated string }
	s.evidence("conversations opened", &c)
	ids, _ := s.planned()
	s.need(c.Image != c.Search && c.Search != c.Regenerated && c.Image != c.Regenerated, "the three opened are %+v", c)
	for _, id := range []string{c.Image, c.Search, c.Regenerated} {
		s.need(slices.Contains(ids, id), "%q was opened and is not in E", id)
	}
}

func (s *cgrState) triesInOrder(most int) {
	if len(s.homes) < 2 || len(s.homes) > most+1 {
		s.tb.Fatalf("%d homes, want that of steps 1-5 and 1 to %d tries", len(s.homes), most)
	}
	seen := map[string]bool{}
	for i, h := range s.homes {
		s.need(!seen[h.Path], "the home of %s served before", h.Serves)
		seen[h.Path] = true
		if i == 0 {
			continue
		}
		want := "ended before the kill"
		if i == len(s.homes)-1 {
			want = "counted"
		}
		s.need(h.Serves == fmt.Sprintf("try %d", i) && h.Outcome == want && h.BeforeFirst != nil && len(h.BeforeFirst) == 0,
			"%s %s and began with %d sessions, want try %d %s on none", h.Serves, h.Outcome, len(h.BeforeFirst), i, want)
	}
	s.need(len(s.gone) == len(s.homes), "%d homes removed of %d", len(s.gone), len(s.homes))
}

func (s *cgrState) killedPartWay() {
	_, all := s.planned()
	h := s.homes[len(s.homes)-1]
	s.need(len(h.AfterFirst) > 0 && len(h.AfterFirst) < len(all), "the kill left %d of %d sessions", len(h.AfterFirst), len(all))
	for _, id := range h.AfterFirst {
		s.need(slices.Contains(all, id), "session %s is of no conversation of E", id)
	}
	s.need(len(h.Staging) == 1, "the kill left the staging files %q, want one", h.Staging)
	s.tb.Logf("%s: the kill left %d of %d sessions", h.Serves, len(h.AfterFirst), len(all))
}

func (s *cgrState) restImported() {
	_, all := s.planned()
	h := s.homes[len(s.homes)-1]
	s.need(slices.Equal(h.AfterRestart, h.AfterFirst) && slices.Equal(h.BeforeSecond, h.AfterFirst), "the restart lists %d sessions, the kill left %d", len(h.AfterRestart), len(h.AfterFirst))
	s.need(slices.Equal(h.AfterSecond, all), "the second import leaves %d sessions, want the %d of E", len(h.AfterSecond), len(all))
}

// neverKilled runs the scenario with a trigger that never fires, so each import ends
// before its kill.
func (s *cgrState) neverKilled(most int, reason string) {
	const file = "xinspect_chat_export_test.go"
	b, err := os.ReadFile(filepath.Join(pcgRoot, filepath.FromSlash(cgrKit), file))
	s.must(err)
	if strings.Count(string(b), cgrPartly) != 1 {
		s.tb.Fatalf("%s no longer holds %q once", file, cgrPartly)
	}
	bin := s.kit("cgr-late", map[string]string{file: strings.Replace(string(b), cgrPartly, "return false, nil", 1)})
	s.runKit("no kill in time", bin, "^"+cgrTest+"$", 6*time.Minute, s.env(cgrInput+"="+s.small()))
	homes, gone := s.listings()
	var got, want []string
	for _, h := range homes {
		got = append(got, h.Serves+" "+h.Outcome)
	}
	want = append(want, "steps 1-5 counted")
	for n := range most {
		want = append(want, fmt.Sprintf("try %d ended before the kill", n+1))
	}
	s.need(slices.Equal(got, want), "the homes are %q, want %q", got, want)
	s.need(s.last.code != 0 && len(s.lines(`^(--- FAIL: `+cgrTest+` \()`)) == 1 && len(s.lines(`_test\.go:\d+: (`+regexp.QuoteMeta(reason)+`)$`)) == 1,
		"the run exits %d, want a failure for %q:\n%s", s.last.code, reason, fsdTail(s.last.out, 30))
	s.need(len(gone) == most+1, "%d homes removed, want %d", len(gone), most+1)
}

func (s *cgrState) gateJudges() {
	file := filepath.Join(pcgTmp, "run.txt")
	s.must(os.WriteFile(file, []byte(pcgRuns[cgrID].out), 0o600))
	s.gate("the judge", "./guarded/", "^TestE2ECgrJudge$", "CGR_RUN="+file, "-overlay="+s.overlay("cgr-judge", "tools/harness-gate/guarded", map[string]string{"zz_e2e_cgr_test.go": cgrJudge}))
	s.passed("TestE2ECgrJudge")
}

// gate runs tests of the gate's own module.
func (s *cgrState) gate(key, pkg, run, env string, flags ...string) {
	args := append([]string{"-C", "tools/harness-gate", "test", "-v", "-count=1", "-timeout=5m"}, flags...)
	code, so, se, err := ldrExec(6*time.Minute, pcgRoot, append(ldrGoEnv(), cgrInput+"=", env), "go", append(args, "-run="+run, pkg)...)
	s.must(err)
	s.last = &pcgRun{code, so + se}
	s.tb.Logf("harness-gate, %s: exit %d", key, code)
}

// ---- the choice and the preflights -------------------------------------------------

// cgrPlan is a row of the feature's plans: the features of each conversation, the one the
// plan skips, and the answer the preflight's choice owes.
type cgrPlan struct {
	Plan    string
	Has     [][2]string
	Skipped string
	want    string
}

func (s *cgrState) plansOf(rows *godog.Table) error {
	return s.tb.run(func() {
		for _, r := range rows.Rows[1:] {
			p := cgrPlan{Plan: r.Cells[0].Value, want: r.Cells[2].Value}
			of, skipped, _ := strings.Cut(r.Cells[1].Value, "; not ")
			p.Skipped = skipped
			for c := range strings.SplitSeq(of, ", ") {
				id, has, ok := strings.Cut(c, ": ")
				s.need(ok, "the features %q do not read", of)
				p.Has = append(p.Has, [2]string{id, has})
			}
			s.plans = append(s.plans, p)
		}
	})
}

func (s *cgrState) choose() {
	b, err := json.Marshal(s.plans)
	s.must(err)
	s.runKit("choice", s.scenarioKit(), "^(TestE2ECgrChoice|TestChatExportChoice)$", 3*time.Minute, s.env("CGR_PLANS="+string(b)))
	s.passed("TestE2ECgrChoice", "TestChatExportChoice")
}

func (s *cgrState) answers() {
	got := map[string]string{}
	for _, l := range s.lines(`: choice: (.*)$`) {
		name, answer, _ := strings.Cut(l, " => ")
		got[name] = answer
	}
	s.need(len(s.plans) == 4 && len(got) == 4, "%d answers to %d plans, want 4", len(got), len(s.plans))
	for _, p := range s.plans {
		s.passed("TestChatExportChoice/" + p.Plan)
		missing, refused := strings.CutPrefix(p.want, "refused: ")
		ok := got[p.Plan] == p.want
		if refused {
			ok = strings.HasPrefix(got[p.Plan], "refused: ") && strings.Contains(got[p.Plan], missing)
		}
		s.need(ok, "%s: the answer is %q, want %q", p.Plan, got[p.Plan], p.want)
		s.tb.Logf("%s: %s", p.Plan, got[p.Plan])
	}
}

// ended requires of the last run that it failed with outcome before any import, its
// preflight record naming what is wrong.
func (s *cgrState) ended(key, outcome, naming string) {
	got := s.lines(`_test\.go:\d+: (.*; preflight record: .*)$`)
	s.need(s.last.code != 0 && !strings.Contains(s.last.out, "--- SKIP:") && len(got) == 1 && strings.HasPrefix(got[0], outcome+"; preflight record: ") && strings.Contains(got[0], naming),
		"%s: exit %d with %q, want %q naming %q:\n%s", key, s.last.code, got, outcome, naming, fsdTail(s.last.out, 30))
	homes, _ := s.listings()
	s.need(len(homes) == 0 && !strings.Contains(s.last.out, ": evidence: conversations to import: "), "%s: an import was made", key)
	s.tb.Logf("%s: %q", key, got)
}

func (s *cgrState) exportEnds(plan, outcome, naming string) error {
	return s.tb.run(func() {
		i := slices.IndexFunc(s.plans, func(p cgrPlan) bool { return p.Plan == plan })
		if i < 0 {
			s.tb.Fatalf("no plan %q", plan)
		}
		var talks []cgrTalk
		for _, h := range s.plans[i].Has {
			talks = append(talks, cgrTalk{id: "conv-" + h[0], has: h[1], broken: h[0] == s.plans[i].Skipped})
		}
		s.runKit(plan, s.scenarioKit(), "^"+cgrTest+"$", 5*time.Minute, s.env(cgrInput+"="+s.export(strings.ReplaceAll(plan, " ", "-"), talks...)))
		s.ended(plan, outcome, naming)
	})
}

func (s *cgrState) withoutEach() {
	text := filepath.Join(pcgTmp, "text.zip")
	s.must(os.WriteFile(text, []byte("not an archive"), 0o600))
	for key, set := range map[string][]string{
		"no export is named":       nil,
		"the export is no ZIP":     {cgrInput + "=" + text},
		"the export lists nothing": {cgrInput + "=" + s.export("empty")},
		"no browser starts":        {cgrInput + "=" + s.small(), "DSH_BROWSER=" + filepath.Join(pcgTmp, "no-browser")},
	} {
		s.runKit(key, s.scenarioKit(), "^"+cgrTest+"$", 5*time.Minute, s.env(set...))
		s.ends[key] = s.last
	}
}

func (s *cgrState) endsAre(rows *godog.Table) error {
	return s.tb.run(func() {
		s.need(len(rows.Rows)-1 == len(s.ends), "%d rows for %d runs", len(rows.Rows)-1, len(s.ends))
		for _, r := range rows.Rows[1:] {
			key := r.Cells[0].Value
			if s.last = s.ends[key]; s.last == nil {
				s.tb.Fatalf("no run %q", key)
			}
			s.ended(key, r.Cells[1].Value, "")
		}
	})
}

func (s *cgrState) routeFails(row string) {
	s.runKit("signed-out route", s.scenarioKit(), "^TestSignedInRoutePreflight$", 6*time.Minute, s.env("CLAUDESTANDIN_URL="+cgrServer.URL+"/signed-out"))
	s.need(s.last.code != 0 && len(s.lines(`^(--- FAIL: TestSignedInRoutePreflight \()`)) == 1, "the route preflight exits %d on a signed-out client:\n%s", s.last.code, fsdTail(s.last.out, 30))
	const test = "TestGuardedBatch5610RouteFailsItsPreflight"
	b, err := os.ReadFile(filepath.Join(pcgRoot, "tools/harness-gate/guardedrun50_test.go"))
	s.must(err)
	s.need(strings.Contains(string(b), "| "+row+" |"), "%s does not ask for the row %q", test, row)
	s.gate("the rows of a failed route", ".", "^"+test+"$", "CGR_RUN=")
	s.passed(test, test+"/signed out", test+"/no client", test+"/no answer", test+"/answer skipped", test+"/answered")
}

func (s *cgrState) committedRow(result string) {
	b, err := plpShow(cgrMerge, "docs/stories/harness-DSH-M5/evidence/DH-S-56.md")
	s.must(err)
	rows := uigTable(string(b), "Scenario", cgrID)
	s.need(len(rows) == 1 && strings.Contains(string(b), "Run kind: rehearsal"), "%d rows of %s in a rehearsal's record, want one", len(rows), cgrID)
	for _, r := range rows {
		s.need(r["Result"] == result && strings.Contains(r["line"], "#preflight"), "the row is %s", r["line"])
	}
}

// ---- the batch record --------------------------------------------------------------

func (s *cgrState) goldenRecord() {
	b, err := os.ReadFile(filepath.Join(pcgRoot, filepath.FromSlash(cgrGolden)))
	s.must(err)
	s.last = &pcgRun{0, strings.ReplaceAll(string(b), "\r\n", "\n")}
	s.homes, s.gone = s.listings()
	var got []string
	for _, h := range s.homes {
		got = append(got, h.Serves+" "+h.Outcome)
	}
	if want := []string{"steps 1-5 counted", "try 1 ended before the kill", "try 2 counted"}; !slices.Equal(got, want) {
		s.tb.Fatalf("the record lists %q, want %q", got, want)
	}
}

func (s *cgrState) ownHomes() {
	for _, h := range s.homes {
		s.need(len(h.Written) > 0, "%s wrote nothing", h.Serves)
		for _, p := range slices.Concat(h.Written, h.Staging) {
			s.need(strings.HasPrefix(path.Clean(p), h.Path+"/"), "%s wrote %s outside its home %s", h.Serves, p, h.Path)
		}
	}
	h := s.homes[2]
	s.need(len(h.Staging) == 1 && slices.Contains(h.Written, h.Staging[0]), "the killed try's staging file %q is not among its written paths", h.Staging)
}

func (s *cgrState) goneAndUnchanged() {
	var paths []string
	for _, h := range s.homes {
		paths = append(paths, h.Path)
	}
	s.need(slices.Equal(s.gone, paths), "the record removes %q, want %q", s.gone, paths)
	before, after := s.lines(`: evidence: owner session list before: (.*)$`), s.lines(`: evidence: owner session list after: (.*)$`)
	s.need(len(before) == 1 && slices.Equal(before, after), "the owner's list is %q before and %q after", before, after)
}

func (s *cgrState) gateReads() { s.gate("the record", "./guarded/", "^"+cgrReader+"$", "CGR_RUN=") }

func (s *cgrState) refuses(rows *godog.Table) error {
	return s.tb.run(func() {
		for _, r := range rows.Rows[1:] {
			s.passed(cgrReader + "/" + r.Cells[0].Value)
		}
	})
}

func InitializeScenario_inspector_timeline_recall_and_chat_import_chat_import_guarded_rehearsal(ctx *godog.ScenarioContext) {
	s := &cgrState{pcgState: pcgState{cpjState: cpjState{woiState: woiState{tb: &pfoTB{TB: pcgOuterT}}}}, ends: map[string]*pcgRun{}}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if end := s.tb.end(); end != nil {
			fmt.Printf("  teardown: %s\n", strings.ReplaceAll(end.Error(), "\n", "\n    | "))
			return c, errors.Join(err, fmt.Errorf("teardown: %w", end))
		}
		return c, err
	})
	(&woiTrace{}).register(ctx)
	step := func(text string, f func()) { ctx.Step(mapcLit(text), s.step(f)) }
	with := func(expr string, f func(string)) {
		ctx.Step(expr, func(a string) error { return s.tb.run(func() { f(a) }) })
	}

	step("a generated export and a local Claude client that stand in for the vendor's services", s.given)
	step("the browser and the Claude Code route pass their preflights before the first import", s.preflights)
	step(`"DH-E-XINSPECT-4" runs on the built dsh`, s.rehearse)
	step("it passed for that dsh and nothing was skipped", s.passedHere)
	step("the export, the client and the owner's home were the suite's own, not this host's", s.ownServices)
	step(`its E is what a dry run of this export marks "import", with the same skipped and omitted figures`, s.dryRun)
	step("the form's import stored exactly E in an empty home, and the command's import added none", s.importedOnce)
	with(`^the scenario's own checks cover "([^"]+)"$`, s.covered)
	with(`^those checks refuse a page whose report differs, as "([^"]+)" proves$`, s.proved)
	step("the three conversations opened are different ones of E", s.opened)

	ctx.Step(`^each of at most (\d+) tries began with an empty home of its own, and only the last one counted$`, func(n int) error {
		return s.tb.run(func() { s.triesInOrder(n) })
	})
	step("the killed host left a proper, non-empty part of E and one staging file", s.killedPartWay)
	step("after the restart the same part was listed, and the second form import stored exactly the rest", s.restImported)
	with(`^the kill's trigger is proved by "([^"]+)"$`, s.proved)
	ctx.Step(`^where every import ends before its kill, the row fails after (\d+) tries with "([^"]+)"$`, func(n int, reason string) error {
		return s.tb.run(func() { s.neverKilled(n, reason) })
	})
	step("the gate finds no fault in the listings of this run", s.gateJudges)

	ctx.Step(mapcLit("the dry-run plans of the preflight's own test"), s.plansOf)
	step("the preflight's choice runs on each", s.choose)
	step("each plan gets its answer", s.answers)
	ctx.Step(`^an export of "([^"]+)" ends DH-E-XINSPECT-4 as "([^"]+)", naming "([^"]+)"$`, s.exportEnds)

	step(`"DH-E-XINSPECT-4" runs with each service missing in turn`, s.withoutEach)
	ctx.Step(mapcLit("the runs end before any import"), s.endsAre)
	with(`^the route preflight fails on a signed-out Claude Code, which the gate records as "([^"]+)"$`, s.routeFails)
	with(`^the committed row of DH-E-XINSPECT-4 reads "([^"]+)" as a rehearsal$`, s.committedRow)

	step("the committed batch record with home 1, a try that ended before the kill and a counted try", s.goldenRecord)
	step("every written path, the killed try's staging file included, is under the home of its own step or try", s.ownHomes)
	step("all three homes are recorded as gone and the owner's session list is unchanged", s.goneAndUnchanged)
	step("the gate reads the record and one altered copy for each refusal", s.gateReads)
	step("it accepts the record", func() { s.passed(cgrReader, cgrReader+"/as written") })
	ctx.Step(mapcLit("it refuses each altered copy"), s.refuses)
}

func TestE2E_inspector_timeline_recall_and_chat_import_chat_import_guarded_rehearsal(t *testing.T) {
	pcgOuterT = t
	pcgBins, pcgRuns, pcgSeen, cgrOwner = map[string]string{}, map[string]*pcgRun{}, nil, ""
	var err error
	if woiKW, err = woiKeywords(cgrName + ".feature"); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	if pcgTmp, err = os.MkdirTemp("", "cgr-"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pfoPoll(func() bool { return os.RemoveAll(pcgTmp) == nil }); err != nil {
			t.Errorf("removing %s: %v", pcgTmp, err)
		}
	})
	// Whatever export this host names is out of reach from here on, for every child too.
	t.Setenv(cgrInput, filepath.Join(pcgTmp, cgrDecoy+".zip"))
	cgrAsked.Store(0)
	cgrServer = cgrClaude(t)
	t.Logf("the host is %s/%s", runtime.GOOS, runtime.GOARCH)
	suite := godog.TestSuite{
		Name:                cgrName,
		ScenarioInitializer: InitializeScenario_inspector_timeline_recall_and_chat_import_chat_import_guarded_rehearsal,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"inspector_timeline_recall_and_chat_import_chat_import_guarded_rehearsal.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace; godog's own report would repeat it out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the chat import guarded rehearsal scenarios failed")
	}
}

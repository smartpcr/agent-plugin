//go:build e2e

package e2e

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// The e2e suite of Stage 3.8 (DH-S-50, P-248 to P-273). The guarded scenarios run
// here with stand-ins for the services nobody provided (testdata/uig). The browser
// rig, the lane-record readers, the trace and the scenario's testing.TB are the
// sibling suites' (pcgState, plpRecord, woiTrace, pfoTB).

const (
	uigFeature = "senders_uploads_importer_and_updater_upload_import_and_update_guarded_rehearsal.feature"
	uigData    = "src/harness/test/e2e/harness-DSH-M5/testdata/uig"
	uigKids    = "src/harness/internal/testkit/scenarios/"
	uigSecret  = "planted-9f3c1d7e5b" // the value testdata/uig/rig plants
	uigStage   = "docs/stories/harness-DSH-M5/evidence/"
	uigRuns50  = uigStage + "runs/DH-S-50-guarded-"
	uigPR      = 1061
	// uigE is the stage's final evidence commit, uigMerge the squash commit of its PR.
	uigE        = "84b71bde06f94bda6eeb75c04bae7f8c8da933cf"
	uigMerge    = "2fa685d99f4d1b4a6f54fff1451d207c566300ba"
	uigWinRun   = "68315be589014bb943fff64ad1dc6ae5f28f32e6" // the hosted Windows run's commit
	uigWin      = "win-84b71bd-20261230T1947Z.txt"
	uigWSL      = "wsl-84b71bd-20261230T2209Z.txt"
	uigModule   = "github.com/smartpcr/agent-plugin/"
	uigInternal = "src/harness/internal/"
	uigNoFigure = "no figure in this record"
)

// uigTests are the guarded scenarios by ID.
var uigTests = map[string]string{
	"DH-E-STORE-3":           "TestRealUpstreamSessionsAreImportedAndAnOlderOneRefused",
	"DH-E-VIEW-4":            "TestNothingIsUploadedWithoutConsentAndAnUploadSurvivesAKill",
	"DH-E-ELECTRONUPDATER-2": "TestTheUpdateReplacesTheProgramAndRefusesWhatItCannotTrust",
	"DH-E-WEBAPP-3":          "TestASecondDeviceFollowsTheSessionAndAReplacedHostOffersAReload",
}

// uigBranches are the head branches whose merged pull request P-266 (1), P-268 (1)
// and P-273 (1) name.
var uigBranches = map[string]string{
	"P-266 (1)": "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-page-notices-and-feedback-dialog-repair-on-main",
	"P-268 (1)": "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-architecture-surface-reader-time-repair-on-main",
	"P-273 (1)": "ws/harness-DSH-M5/phase-rehearsal-finding-repair-recovery-stage-upload-resume-language-and-host-notice-repair-on-main",
}

// uigChecks are the failures a passed run rules out: each text must be in the
// scenario's test, so that a check taken out of it fails here.
var uigChecks = map[string]string{
	"the running host still reporting N": "the running host's page no longer reports",
	"the pending restart":                "the running host never said a restart is pending",
	"one address over TLS":               "want one over TLS",
	"the sign-in notice":                 "the notice of the second machine's sign-in on the first page",
	"the owner's language":               "want the owner's %q against the browser's own",
	"the stopped host":                   `(4) \"host not reachable\" on the `,
	"the reload offer":                   "the reload prompt on the ",
	"no reload by itself":                "page reloaded by itself",
	"the kept draft":                     "the draft still in the second machine's composer",
}

type uigSaid struct {
	Kind, State string
	Why         []string
}

type uigState struct {
	pcgState
	id       string // the guarded scenario of this Gherkin scenario
	provided bool   // the runner's own service, not a stand-in
	root     string
	capture  string
	built    string
	sums     map[string]string   // version to the program's sha256
	closed   bool                // DH-S-48, as the guarded batch reads it
	rows     map[string][]string // the rows each record has before lane windows
	records  map[string]string
	said     map[string]uigSaid
	win      *plpRecord
	head     string
}

// ---- The scenarios this host runs itself -------------------------------------

func (s *uigState) standIn(id, variable, what string) {
	s.id, s.provided = id, os.Getenv(variable) != ""
	if s.provided {
		fmt.Printf("  %s is set: the provided service is used\n", variable)
	} else {
		fmt.Printf("  %s is unset: a stand-in plays the service: %s\n", variable, what)
	}
}

func (s *uigState) setenv(k, v string) {
	old, had := os.LookupEnv(k)
	s.must(os.Setenv(k, v))
	s.tb.Cleanup(func() {
		if err := os.Unsetenv(k); had && err == nil {
			_ = os.Setenv(k, old)
		}
	})
}

func (s *uigState) write(name string, b []byte) {
	s.must(os.MkdirAll(filepath.Dir(name), 0o755))
	s.must(os.WriteFile(name, b, 0o600))
}

func (s *uigState) read(name string) []byte {
	b, err := os.ReadFile(name)
	s.must(err)
	return b
}

// sessions makes the root of STORE-3 from the importer's fixtures, and upstream's
// export beside it.
func (s *uigState) sessions() {
	s.standIn("DH-E-STORE-3", "DSH_UPSTREAM_SESSIONS_DIR", "a session of the importer's own fixtures, and it again with a format-3 header")
	s.driverReady()
	if s.root = os.Getenv("DSH_UPSTREAM_SESSIONS_DIR"); s.provided {
		return
	}
	s.root = filepath.Join(pcgTmp, "upstream")
	from := filepath.Join(pcgRoot, "src/harness/internal/session/upstreamimport/testdata/format4")
	s.must(os.CopyFS(filepath.Join(s.root, "attachments"), os.DirFS(filepath.Join(from, "attachments"))))
	log := string(s.read(filepath.Join(from, "--work-demo--", "sess-a", "session.v4.jsonl")))
	old := strings.Replace(strings.Replace(log, `"version":4`, `"version":3`, 1), `"id":"sess-a"`, `"id":"sess-old"`, 1)
	s.need(strings.Contains(old, `"version":3`) && strings.Contains(old, "sess-old"), "the fixture's header is not one of format 4: %.200s", log)
	s.write(filepath.Join(s.root, "--work-demo--", "sess-a", "session.v4.jsonl"), []byte(log))
	s.write(filepath.Join(s.root, "--work-demo--", "sess-old", "session.v4.jsonl"), []byte(old))
	s.write(filepath.Join(s.root+".export", "sess-a.json"), []byte(
		`[{"role":"system","text":"You are a careful assistant."},{"role":"user","text":"Summary so far: notes.txt says buy milk."}]`))
	s.setenv("DSH_UPSTREAM_SESSIONS_DIR", s.root)
}

func (s *uigState) runs(id string) {
	s.wait("dsh's default port, held by another program", func() bool {
		l, err := net.Listen("tcp", "127.0.0.1:3080")
		return err == nil && l.Close() == nil
	})
	s.scenarios(id, "^"+uigTests[id]+"$", id, true, 20*time.Minute)
	if s.last.code != 0 {
		fmt.Println(fsdTail(s.last.out, 150)) // the host's own start report is long
	}
}

func (s *uigState) passedHere() {
	s.onlyPassed(uigTests[s.id])
	s.reportRows(s.id)
}

// imports runs the import itself, for the counts the scenario does not print.
func (s *uigState) imports() {
	type result struct {
		Sessions, AlreadyImported []struct {
			ID     string
			Events int
		}
		Refusals []struct{ File, Reason, Message string }
	}
	home := filepath.Join(pcgTmp, "import-home")
	var got [2]result
	for i := range got {
		code, so, se, err := ldrExec(5*time.Minute, pcgRoot, ldrGoEnv(), pcgBins["dsh"], "--home", home, "import", "upstream", s.root, "--json")
		s.must(err)
		s.need(code != 0, "import %d exited 0 though it refused a file", i+1)
		if err := json.Unmarshal([]byte(so), &got[i]); err != nil {
			s.tb.Fatalf("import %d: %v\n%s%s", i+1, err, so, se)
		}
		fmt.Printf("  import %d: %+v\n", i+1, got[i])
	}
	first, again := got[0], got[1]
	s.need(len(first.Sessions) > 0 && len(first.AlreadyImported) == 0 && (s.provided || len(first.Sessions) == 1), "the first import lists %+v", first)
	for _, x := range first.Sessions {
		s.need(x.Events > 0, "session %s was imported with no events", x.ID)
	}
	s.need(len(again.Sessions) == 0 && len(again.AlreadyImported) == len(first.Sessions), "importing again lists %+v", again)
	s.need(len(first.Refusals) > 0 && len(again.Refusals) == len(first.Refusals), "the refusals are %+v, then %+v", first.Refusals, again.Refusals)
}

func (s *uigState) refused(reason string) {
	got := s.lines(`refused (.*)$`)
	s.need(len(got) > 0, "the run logs no refusal")
	for _, l := range got {
		s.need(strings.Contains(l, ": "+reason+": "), "refused %s, want %s", l, reason)
		fmt.Println("  refused " + l)
	}
}

func (s *uigState) listings() {
	before, after := s.lines(`evidence: home before import: (.*)$`), s.lines(`evidence: home after import: (.*)$`)
	if len(before) != 1 || len(after) != 1 || before[0] == after[0] {
		s.tb.Fatalf("the listings are %q and %q, want one of each and different", before, after)
	}
	s.need(s.provided || !strings.Contains(before[0], "dsh.db") && strings.Contains(after[0], "dsh.db"), "the home after the import is %s", after[0])
	fmt.Printf("  before: %s\n  after: %s\n", before[0], after[0])
}

// rehearsed is DH-S-50.md as this stage merged it: Stage 11.1 replaces its rows and
// its run kind with the counted run's.
func (s *uigState) rehearsed() string {
	b, err := plpShow(uigMerge, uigStage+"DH-S-50.md")
	s.must(err)
	return string(b)
}

// dropped: a stand-in's run gives the scenario no result; the committed row says so.
func (s *uigState) dropped(id, result string) {
	rows := uigTable(s.rehearsed(), "Scenario", id)
	s.need(len(rows) == 1, "%d rows of %s, want one", len(rows), id)
	for _, r := range rows {
		s.need(r["Result"] == result && r["Run kind"] == "rehearsal" && strings.Contains(r["line"], "#preflight"), "the row is %s", r["line"])
	}
}

// uigTable returns the rows whose key column reads id, of the first table that has
// the column, each cell by its heading and the whole line under "line".
func uigTable(doc, key, id string) []map[string]string {
	var head []string
	var out []map[string]string
	for l := range strings.Lines(strings.ReplaceAll(doc, "\r\n", "\n")) {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "|") {
			if head != nil {
				break
			}
			continue
		}
		cells := strings.Split(strings.Trim(l, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if head == nil {
			if cells[0] == key {
				head = cells
			}
			continue
		}
		if cells[0] == id && len(cells) == len(head) {
			row := map[string]string{"line": l}
			for i, h := range head {
				row[h] = cells[i]
			}
			out = append(out, row)
		}
	}
	return out
}

// endpoint names what answers for the vendor; linux.sh starts it beside the scenario.
func (s *uigState) endpoint() {
	s.standIn("DH-E-VIEW-4", "DSH_VENDOR_UPLOAD_URL", "a recording proxy on loopback that answers for the vendor and the model")
	if s.provided {
		s.driverReady()
		s.capture = os.Getenv("DSH_SCENARIO_M5_PROXY_LOG")
	}
}

func (s *uigState) uploads() {
	if s.provided {
		s.runsNative(s.id)
		return
	}
	s.onLinux(s.id, "upload", uigSecret)
	s.capture = filepath.Join(s.built, "capture.log")
	s.accountProbed()
}

// accountProbed checks the preflight against the capture: the endpoint refused the
// no-op without the test account's token, and then took it from that account.
func (s *uigState) accountProbed() {
	var got []string
	for l := range strings.Lines(string(s.read(s.capture))) {
		if a, ok := strings.CutPrefix(strings.TrimSpace(l), "GET https://vendor.test/v1/logs answered "); ok {
			got = append(got, a)
		}
	}
	want := []string{`401 {"account":""}`, `200 {"account":"uig-test","uploads":"opted-in"}`}
	s.need(slices.Equal(got, want), "the endpoint answered the no-op %q, want %q", got, want)
	fmt.Printf("  the endpoint answered the no-op without the account %s, with it %s\n", got[0], got[1])
}

// captured returns the capture's uploads and prompts sent to url.
func (s *uigState) captured(url string) []string {
	var out []string
	for l := range strings.Lines(string(s.read(s.capture))) {
		if strings.HasPrefix(l, "POST "+url) {
			out = append(out, l)
		}
	}
	return out
}

func (s *uigState) promptsArrived() {
	if s.provided {
		return // the scenario waits for each turn's request itself (m5Turn)
	}
	sent := strings.Join(s.captured("https://model.test/"), "")
	for _, p := range []string{"cat planted.txt", "Say done."} {
		s.need(strings.Contains(sent, p), "no request to the model holds the prompt %q", p)
	}
}

func (s *uigState) beforeConsent() {
	got := s.lines(`evidence: uploads captured before consent: (\d+) records, counted from before the host started`)
	s.need(slices.Equal(got, []string{"0"}), "uploads captured before the consent: %q, want one line saying 0", got)
}

func (s *uigState) afterConsent() {
	sum, err := uigUploads(s.last.out)
	s.must(err)
	fmt.Println("  " + sum)
}

var (
	uigSent = regexp.MustCompile(`evidence: uploads captured after consent: (\d+) previewed, (\d+) before the kill, (\d+) after the restart`)
	uigMark = regexp.MustCompile(`evidence: upload log: watermark at the kill covers (\d+) records; after the restart delivered through .*, ended (\[.*\])`)
)

// uigUploads judges the scenario's counts: a kill between two records, a resume
// that sends each record past the recorded watermark and no other.
func uigUploads(out string) (string, error) {
	c, w := uigSent.FindStringSubmatch(out), uigMark.FindStringSubmatch(out)
	if c == nil || w == nil {
		return "", errors.New("the run does not log its counts and its watermark")
	}
	var n [4]int
	for i, t := range []string{c[1], c[2], c[3], w[1]} {
		n[i], _ = strconv.Atoi(t)
	}
	previewed, before, after, mark := n[0], n[1], n[2], n[3]
	if mark < 1 || before < mark || before > mark+1 || before >= previewed || mark+after != previewed || after < 1 {
		return "", fmt.Errorf("%d previewed, %d before the kill, watermark at %d, %d after the restart: not a resume behind the watermark", previewed, before, mark, after)
	}
	return fmt.Sprintf("%d confirmed: %d before the kill, watermark at %d, %d after the restart", previewed, before, mark, after), nil
}

func (s *uigState) ended(state string) {
	w := uigMark.FindStringSubmatch(s.last.out)
	s.need(w != nil && w[2] == "["+state+"]", "the upload log ends %q, want one end, %s", w, state)
}

func (s *uigState) masked() {
	if s.provided {
		return // the scenario reads the provided proxy's capture itself
	}
	got := s.captured("https://vendor.test/v1/logs")
	all := strings.Join(got, "")
	s.need(len(got) > 0 && !strings.Contains(all, uigSecret), "%d requests reached the endpoint; the planted value is in one, or none came", len(got))
	s.need(strings.Contains(all, "[redacted"), "no record that left the machine holds a mask")
	fmt.Printf("  %d requests to the endpoint, none with the planted value\n", len(got))
}

// ---- The updater's feed, and the runs on Linux --------------------------------

var uigBuiltOnce struct {
	dir  string
	sums map[string]string
}

// feed builds N and N+1 for Linux with the test key, their signed feeds, the
// scenario tests and the rig.
func (s *uigState) feed(n, next string) {
	if uigBuiltOnce.dir == "" {
		dir, sums := filepath.Join(pcgTmp, "linux"), map[string]string{}
		s.must(os.MkdirAll(dir, 0o755))
		env := fsdEnv(ldrGoEnv(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
		mod := filepath.Join(pcgRoot, "src/harness")
		build := func(args ...string) {
			code, so, se, err := ldrExec(10*time.Minute, mod, env, "go", args...)
			s.must(err)
			if code != 0 {
				s.tb.Fatalf("go %s: exit %d\n%s", strings.Join(args, " "), code, fsdTail(so+se, 30))
			}
		}
		for v, feed := range map[string]string{n: "previous/stable", next: "stable"} {
			bin := filepath.Join(dir, "dsh-"+v)
			build("build", "-trimpath", "-tags", "dsh_testupdatekey", "-ldflags", "-s -w -X main.version="+v, "-o", bin, "./cmd/dsh")
			sums[v] = fmt.Sprintf("sha256:%x", sha256.Sum256(s.read(bin)))
			s.archive(filepath.Join(dir, "feed", feed, fmt.Sprintf("dsh_%s_linux_%s.tar.gz", v, runtime.GOARCH)), s.read(bin))
		}
		build("test", "-c", "-tags", "scenario", "-o", filepath.Join(dir, "scenarios"), "./internal/testkit/scenarios")
		build("build", "-o", filepath.Join(dir, "rig"), "./test/e2e/harness-DSH-M5/testdata/uig/rig")
		for _, layer := range []string{"route.yml", "upload.yml"} {
			s.write(filepath.Join(dir, layer), s.read(filepath.Join(pcgRoot, uigData, layer)))
		}

		gate := filepath.Join(pcgTmp, "gate.exe")
		_, err := s.run(5*time.Minute, "go", "-C", "tools/harness-gate", "build", "-tags", "dsh_testupdatekey", "-o", gate, ".")
		s.must(err)
		// The test key is in the repository; no release is ever signed with it.
		key := string(s.read(filepath.Join(pcgRoot, "tools/harness-gate/publish/testdata/updatekey/test.key")))
		at := func(p string) string { return filepath.Join(dir, "feed", p) }
		for _, args := range [][]string{
			{"--version", n, "--dir", at("previous/stable")},
			{"--version", next, "--dir", at("stable"), "--tampered", at("tampered/stable"), "--foreign", at("foreign/stable")},
		} {
			code, so, se, err := ldrExec(2*time.Minute, pcgRoot, fsdEnv(ldrGoEnv(), "DSH_UPDATE_KEY="+key), gate, append([]string{"update-metadata"}, args...)...)
			s.must(err)
			if code != 0 {
				s.tb.Fatalf("fail (preflight: service:published-release): update-metadata: exit %d\n%s", code, fsdTail(so+se, 20))
			}
		}
		uigBuiltOnce.dir, uigBuiltOnce.sums = dir, sums
	}
	s.built, s.sums = uigBuiltOnce.dir, map[string]string{"before": uigBuiltOnce.sums[n], "after": uigBuiltOnce.sums[next]}
	fmt.Printf("  N %s %s\n  N+1 %s %s\n", n, s.sums["before"], next, s.sums["after"])
}

func (s *uigState) archive(name string, program []byte) {
	s.must(os.MkdirAll(filepath.Dir(name), 0o755))
	f, err := os.Create(name)
	s.must(err)
	z := gzip.NewWriter(f)
	t := tar.NewWriter(z)
	for _, e := range []struct {
		name string
		mode int64
		b    []byte
	}{{"dsh", 0o755, program}, {"LICENSE", 0o644, []byte("test build\n")}} {
		s.must(t.WriteHeader(&tar.Header{Name: e.name, Mode: e.mode, Size: int64(len(e.b))}))
		_, err := t.Write(e.b)
		s.must(err)
	}
	s.must(errors.Join(t.Close(), z.Close(), f.Close()))
}

// onLinux runs testdata/uig/linux.sh on this Linux, or in the WSL distribution.
func (s *uigState) onLinux(id, mode string, more ...string) {
	s.id = id
	name, args, at := "bash", []string(nil), func(p string) string { return p }
	if runtime.GOOS == "windows" {
		name, args = "wsl.exe", []string{"-d", dbcDistro, "-e", "bash"}
		at = func(p string) string {
			return "/mnt/" + strings.ToLower(p[:1]) + filepath.ToSlash(p[2:])
		}
	}
	args = append(args, at(filepath.Join(pcgRoot, uigData, "linux.sh")), at(s.built), at(pcgRoot), mode, id)
	args = append(args, more...)
	began := time.Now()
	code, so, se, err := ldrExec(16*time.Minute, pcgRoot, os.Environ(), name, args...)
	s.must(err)
	s.last = &pcgRun{code, so + se}
	s.need(!strings.Contains(so, "fail (preflight"), "%s", fsdTail(so+se, 20))
	fmt.Printf("  %s on Linux: exit %d after %.0fs\n", id, code, time.Since(began).Seconds())
}

// uigLinuxHost refuses to run a scenario "on Linux" natively on another system.
func uigLinuxHost(goos string) error {
	if goos != "linux" {
		return fmt.Errorf("fail (preflight: service:linux-wsl): a provided service is used from this host itself, which is %s; run the suite on Linux", goos)
	}
	return nil
}

// runsNative runs a Linux scenario against the provided service. linux.sh cannot: it
// sets the stand-in's address and has no network but its own.
func (s *uigState) runsNative(id string) {
	s.must(uigLinuxHost(runtime.GOOS))
	s.runs(id)
}

func (s *uigState) secondDevice() {
	s.standIn("DH-E-WEBAPP-3", "DSH_SECOND_BROWSER_URL", "a Chromium in a network namespace of its own, at 10.77.0.2")
	if s.provided {
		s.runsNative(s.id)
		return
	}
	s.onLinux(s.id, "reload")
}

func (s *uigState) passedLinux() {
	s.onlyPassed(uigTests[s.id])
	got := s.lines(`scenario report .*?: (\{"kind":"scenario".*\})$`)
	s.need(len(got) == 1 && strings.Contains(got[0], `"`+s.id+`"`) && strings.Contains(got[0], `"passed"`), "report rows %q, want one of %s, passed", got, s.id)
}

func (s *uigState) replaced() {
	for when, want := range s.sums {
		got := s.lines(`evidence: binary sha256 ` + when + ` update: (\S+)`)
		s.need(len(got) == 1 && (s.provided || got[0] == want), "sha256 %s the update: %q, want %s", when, got, want)
	}
	s.need(s.sums["before"] != s.sums["after"], "N and N+1 are the same program")
}

func (s *uigState) refusals() {
	for what, reason := range map[string]string{"(2) the tampered archive": "update/digest", "(2) the foreign-key feed": "update/signature", "(3) the read-only copy": "update/not-owned"} {
		// dsh gives the reason on the line after the feed it read.
		got := regexp.MustCompile(regexp.QuoteMeta(what)+` refused: exit [1-9]\d*, .*\r?\n\s+dsh update: (\S+): `).FindAllStringSubmatch(s.last.out, -1)
		s.need(len(got) == 1 && got[0][1] == reason, "%s: %q, want one refusal with %s", what, got, reason)
	}
}

func (s *uigState) checks(list string) {
	files, err := filepath.Glob(filepath.Join(pcgRoot, uigKids, "*_scenario_test.go"))
	s.must(err)
	var src string
	for _, f := range files {
		if b := string(s.read(f)); strings.Contains(b, "func "+uigTests[s.id]+"(") {
			_, src, _ = strings.Cut(b, "func "+uigTests[s.id]+"(")
			src, _, _ = strings.Cut(src, "\n}\n")
		}
	}
	for _, name := range strings.Split(list, ", ") {
		want, known := uigChecks[name]
		s.need(known && strings.Contains(src, want), "%s does not check %s", uigTests[s.id], name)
	}
}

// ---- The hosted Windows run ---------------------------------------------------

func (s *uigState) windowsRecord(sha string) {
	s.git = alrGit{dir: pcgRoot}
	b, err := plpShow("HEAD", uigRuns50+"50.9u-windows-"+sha+".txt")
	s.must(err)
	s.last = &pcgRun{0, strings.ReplaceAll(string(b), "\r\n", "\n")}
	s.need(strings.HasPrefix(uigWinRun, sha), "%s is not the run's commit", sha)
}

func (s *uigState) sameCode() {
	_, err := s.git.out("fetch", "--no-tags", "--quiet", "origin", "main")
	s.must(err)
	s.fetchFrom(uigPR, uigWinRun)
	files, err := s.git.changed(uigWinRun, uigMerge, "src/harness", ":(exclude)src/harness/test/e2e")
	s.must(err)
	for _, f := range files {
		s.need(strings.HasSuffix(f, "_test.go") && path.Base(f) != "updater_swap_scenario_test.go", "%s changed after the Windows run", f)
	}
}

func (s *uigState) windowsPassed(n, next string) { s.must(uigWindows(s.last.out, n, next)) }

// uigWindows judges the sealed record of the updater's Windows run.
func uigWindows(rec, n, next string) error {
	if !plpSealed([]byte(rec)) {
		return errors.New("the record is not sealed")
	}
	for _, want := range []string{"\ncommit: " + uigWinRun + "\n", "\ntree: clean", "\nRun kind: rehearsal\n", "\nexit: 0\n",
		"--- PASS: " + uigTests["DH-E-ELECTRONUPDATER-2"] + " (", fmt.Sprintf("evidence: versions: N %s, N+1 %s, windows/amd64\n", n, next)} {
		if !strings.Contains("\n"+rec, want) {
			return fmt.Errorf("the record has no %q", strings.TrimSpace(want))
		}
	}
	sums := regexp.MustCompile(`_test\.go:\d+: evidence: binary sha256 (?:before|after) update: (sha256:[0-9a-f]{64})`).FindAllStringSubmatch(rec, -1)
	if len(sums) != 2 || sums[0][1] == sums[1][1] || strings.Contains(rec, "--- SKIP") {
		return fmt.Errorf("the record's checksums are %q, want two different ones and no skip", sums)
	}
	return nil
}

func (s *uigState) updaterRows(want *godog.Table) error {
	return s.tb.run(func() {
		rows := uigTable(s.rehearsed(), "Scenario", "DH-E-ELECTRONUPDATER-2")
		for _, w := range want.Rows[1:] {
			lane, result, kind := w.Cells[0].Value, w.Cells[1].Value, w.Cells[2].Value
			n := 0
			for _, r := range rows {
				if r["Lane"] == lane {
					n++
					s.need(r["Result"] == result && r["Run kind"] == kind, "the %s row is %s", lane, r["line"])
				}
			}
			s.need(n > 0, "no row on lane %s", lane)
		}
	})
}

// ---- GuardedBatchState and the committed record -------------------------------

// uigRecord is a DH-S-50 record marked runKind with rows, as the evidence writes one.
func uigRecord(runKind string, rows ...string) string {
	return "# DH-S-50\n\nClosure status: open\nRun kind: " + runKind + "\n\n## Steps\n\n| Step | Deliverable | Commit |\n| --- | --- | --- |\n" +
		"\n## Scenarios\n\n| Scenario | Variant | Venue | Environment | Commit | Result | Artifacts | Preflight | Lane | Run kind | Record |\n|" + strings.Repeat(" --- |", 11) + "\n" +
		strings.Join(rows, "\n") + "\n\n## Manual checks register\n\n| Step | Check | Seen | Operator | Commit | Label |\n| --- | --- | --- | --- | --- | --- |\n" +
		"\n## Owner defaults (M2-C-4)\n\n| Default | Raised in | Confirmed | By | Commit |\n| --- | --- | --- | --- | --- |\n"
}

func uigRow(id, lane, result, preflight, kind, batch string) string {
	return fmt.Sprintf("| %s | %s | guarded | %s | 0123abcd | %s | `run` | %s | %s | %s | [run](runs/DH-S-50-guarded-%s%s-0123abc.txt) |",
		id, map[string]string{"wsl": "Linux (WSL)", "windows": "windows"}[lane], lane, result, preflight, lane, kind, batch, lane)
}

// sixRecords makes the six records alike, with every row but those of lane windows.
func (s *uigState) sixRecords() {
	s.closed, s.rows, s.records = true, map[string][]string{}, map[string]string{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		for _, id := range []string{"DH-E-STORE-3", "DH-E-STORE-4", "DH-E-VIEW-4", "DH-E-WEBAPP-3"} {
			s.rows[name] = append(s.rows[name], uigRow(id, "wsl", "passed", "--", "counted", ""))
		}
		s.rows[name] = append(s.rows[name], uigRow("DH-E-ELECTRONUPDATER-2", "wsl", "passed", "--", "counted", "50.9u-"))
		s.records[name] = uigRecord("counted", s.rows[name]...)
	}
	s.states()
	for name, got := range s.said {
		s.need(got.Kind == "counted" && len(got.Why) == 1 && strings.Contains(got.Why[0], "no counted row on lane windows"),
			"record %s is %+v, want one marked counted that lacks only its windows row", name, got)
	}
	fmt.Printf("  %d records, each lacking only its windows row\n", len(s.said))
}

// windowsLane adds each record's row of lane windows, where the table gives one.
func (s *uigState) windowsLane(want *godog.Table) error {
	return s.tb.run(func() {
		seen := map[string]bool{}
		for _, w := range want.Rows[1:] {
			c := func(i int) string { return w.Cells[i].Value }
			s.need(s.rows[c(0)] != nil && !seen[c(0)], "case %q names no record, or one twice", c(0))
			seen[c(0)] = true
			if c(1) != "" {
				s.records[c(0)] = uigRecord("counted", append(s.rows[c(0)], uigRow("DH-E-ELECTRONUPDATER-2", "windows", c(2), c(3), c(1), "50.9u-"))...)
			}
		}
		s.need(len(seen) == len(s.records), "the table has %d cases for %d records", len(seen), len(s.records))
	})
}

// states asks GuardedBatchState, by a program laid over the gate's module.
func (s *uigState) states() {
	in, err := json.Marshal(map[string]any{"Closed": s.closed, "Records": s.records})
	s.must(err)
	mod := filepath.Join(pcgRoot, "tools/harness-gate")
	lay, err := json.Marshal(map[string]map[string]string{"Replace": {
		filepath.Join(mod, "closure/uigstates/main.go"): filepath.Join(pcgRoot, uigData, "states.go.txt")}})
	s.must(err)
	records, overlay := filepath.Join(pcgTmp, "records.json"), filepath.Join(pcgTmp, "overlay.json")
	s.write(records, in)
	s.write(overlay, lay)
	code, so, se, err := ldrExec(5*time.Minute, mod, ldrGoEnv(), "go", "run", "-overlay", overlay, "./closure/uigstates", records)
	s.must(err)
	if code != 0 {
		s.tb.Fatalf("GuardedBatchState: exit %d\n%s", code, fsdTail(se, 20))
	}
	s.said = nil
	s.must(json.Unmarshal([]byte(so), &s.said))
	s.need(len(s.said) == len(s.records), "GuardedBatchState answered for %d of %d records", len(s.said), len(s.records))
}

func (s *uigState) statesAre(want *godog.Table) error {
	return s.tb.run(func() {
		for _, w := range want.Rows[1:] {
			name, state, why := w.Cells[0].Value, w.Cells[1].Value, w.Cells[2].Value
			got := s.said[name]
			fmt.Printf("  (%s) %s %q\n", name, got.State, got.Why)
			ok := got.State == state && (why == "") == (len(got.Why) == 0)
			if why != "" {
				ok = ok && slices.ContainsFunc(got.Why, func(b string) bool { return strings.Contains(b, "DH-E-ELECTRONUPDATER-2") && strings.Contains(b, why) })
			}
			s.need(ok, "(%s) is %s %q, want %s naming %q", name, got.State, got.Why, state, why)
		}
	})
}

func (s *uigState) committedRecord(sha string) {
	b, err := plpShow("HEAD", uigRuns50+"50.9-wsl-"+sha+".txt")
	s.must(err)
	s.last = &pcgRun{0, strings.ReplaceAll(string(b), "\r\n", "\n")}
	s.need(plpSealed([]byte(s.last.out)) && strings.Contains(s.last.out, "\nRun kind: rehearsal\n"), "the runner record is not a sealed rehearsal")
	s.records = map[string]string{"committed": s.rehearsed()}
}

func (s *uigState) policyRow(result string) {
	for _, r := range uigTable(s.records["committed"], "Scenario", "DH-E-STORE-4") {
		s.need(r["Result"] == result && r["Run kind"] == "rehearsal", "the row is %s", r["line"])
	}
	s.need(len(uigTable(s.records["committed"], "Scenario", "DH-E-STORE-4")) == 1, "not one row of DH-E-STORE-4")
	rows := s.lines(`^row: (\| DH-E-STORE-4 .*)$`)
	s.need(len(rows) == 1 && strings.Contains(rows[0], "| "+result+" |") && !strings.Contains(rows[0], "dropped"), "the runner's row is %q", rows)
	s.need(strings.Contains(s.last.out, "needs a vendor credential the credential policy withholds; it starts nothing"), "the runner does not say that it started nothing")
}

func (s *uigState) recordsHold() {
	out, err := s.run(5*time.Minute, "go", "-C", "tools/harness-gate", "run", ".", "records", "--story", "harness:DSH-M5", "--root", "../..")
	s.must(err)
	s.need(regexp.MustCompile(`harness:DSH-M5: \d+ stage records hold their shape`).MatchString(out), "harness-gate records says %s", out)
}

func (s *uigState) neverCounts() {
	s.closed = true // the state that would let the record count, were it not a rehearsal
	s.states()
	got := s.said["committed"]
	s.need(got.Kind == "rehearsal" && got.State == "rehearsed, not counted" && len(got.Why) > 0, "the committed record is %+v, want a rehearsal that is not counted", got)
}

// ---- The two lane records -----------------------------------------------------

func (s *uigState) pullRequest() {
	s.gh(nil, "auth", "status")
	var pr struct {
		Body string
		Head struct{ SHA string }
	}
	s.gh(&pr, "api", fmt.Sprintf("repos/%s/pulls/%d", alrSlug, uigPR))
	s.git, s.head, plpSuite.repo = alrGit{dir: pcgRoot}, pr.Head.SHA, pcgRoot
	s.body = s.description(uigPR, pr.Body)
	_, err := s.git.out("fetch", "--no-tags", "--quiet", "origin", "main")
	s.must(err)
	s.fetchFrom(uigPR, s.head)
	s.fetchFrom(uigPR, uigE)
	s.ancestor(uigE, s.head)
}

func (s *uigState) ancestor(a, b string) {
	ok, err := s.git.yes("merge-base", "--is-ancestor", a, b)
	s.must(err)
	s.need(ok, "%s is no ancestor of %s", a, b)
}

func (s *uigState) sevenLines(want *godog.Table) error {
	return s.tb.run(func() {
		for _, w := range want.Rows[1:] {
			label, pr := w.Cells[0].Value, w.Cells[1].Value
			var merge string
			if branch := uigBranches[pr]; branch != "" {
				var got []struct{ MergeCommit struct{ OID string } }
				s.gh(&got, "pr", "list", "--repo", alrSlug, "--state", "merged", "--head", branch, "--json", "number,mergeCommit")
				if len(got) != 1 {
					s.tb.Fatalf("%d merged pull requests of %s, want one", len(got), pr)
				}
				merge = got[0].MergeCommit.OID
			} else {
				var got struct {
					Merged bool
					Merge  string `json:"merge_commit_sha"`
				}
				s.gh(&got, "api", "repos/"+alrSlug+"/pulls/"+pr)
				s.need(got.Merged, "#%s is not merged", pr)
				merge = got.Merge
			}
			var named []string
			for l := range strings.Lines(s.body) {
				if rest, ok := strings.CutPrefix(strings.TrimSpace(l), label+": "); ok {
					named = append(named, rest)
				}
			}
			s.need(slices.Equal(named, []string{merge}), "%q names %q, want %s", label, named, merge)
			s.ancestor(merge, uigE)
			fmt.Printf("  %s: %s, an ancestor of E\n", label, alr7(merge))
		}
	})
}

func (s *uigState) record(name string) *plpRecord {
	r, err := plpReadRecord("HEAD", plpRuns+name)
	s.must(err)
	return r
}

func (s *uigState) qualify() {
	base, err := s.git.line("merge-base", "origin/main", uigE)
	s.must(err)
	diff, err := s.git.changed(base, uigE)
	s.must(err)
	for _, name := range []string{uigWin, uigWSL} {
		r := s.record(name)
		s.need(plpSealed(r.content), "%s is not sealed", name)
		sum, err := uigQualifies(r, diff, name == uigWin)
		s.need(err == nil, "%s: %v", name, err)
		fmt.Printf("  %s: %s\n", name, sum)
	}
}

const uigBudget = "TestBudgetDirSourceFirstMatches"

var uigFailed = regexp.MustCompile(`^\s*--- FAIL: (\w+)`)

// uigQualifies judges a lane record of E by P-194 (1): 14 gates ran on a clean E.
// Coverage may fail for packages the stage does not change; on Windows the search
// budget may miss its time (P-153 (2)), which leaves that budget pending.
func uigQualifies(r *plpRecord, diff []string, windows bool) (string, error) {
	if r.header["commit"] != uigE || !strings.HasPrefix(r.header["tree"], "clean") || r.exit == "" {
		return "", fmt.Errorf("a record of %q, tree %q, exit %q; want a finished one of a clean E", r.header["commit"], r.header["tree"], r.exit)
	}
	gate, gates, over := "", 0, 0
	var failed, under []string
	for _, l := range r.output {
		if m := wfgGate.FindStringSubmatch(l); m != nil {
			gate, gates = m[1], gates+1
		} else if m := wfgFail.FindStringSubmatch(l); m != nil {
			failed = append(failed, m[1])
		} else if m := wfgCover.FindStringSubmatch(l); m != nil {
			if slices.ContainsFunc(diff, func(f string) bool { return path.Dir(f) == m[1] }) {
				return "", fmt.Errorf("%s is under 85%% and the stage changes it", m[1])
			}
			under = append(under, m[1])
		} else if m := uigFailed.FindStringSubmatch(l); m != nil && (gate != "budget" || m[1] != uigBudget) {
			return "", fmt.Errorf("%s failed in gate %s", m[1], gate)
		} else if strings.Contains(l, "remove its CoverageDebt entry") || strings.Contains(l, "[build failed]") || strings.HasPrefix(l, "panic: ") {
			return "", fmt.Errorf("gate %s has a failure that nothing sets aside: %s", gate, l)
		} else if gate == "budget" && strings.Contains(l, "searches, over the budget of") {
			over++
		}
	}
	if gates != 14 || (r.exit == "0") != (len(failed) == 0) {
		return "", fmt.Errorf("%d gates ran, exit %s with %q failed", gates, r.exit, failed)
	}
	for _, g := range failed {
		if !(g == "coverage" && len(under) > 0 || g == "budget" && windows && over > 0) {
			return "", fmt.Errorf("gate %s failed and nothing sets it aside", g)
		}
	}
	return fmt.Sprintf("14 gates; failed %q: packages outside the diff %q, %d pending budget times", failed, under, over), nil
}

func (s *uigState) coverage(list *godog.DocString) error {
	return s.tb.run(func() {
		packages := strings.Fields(list.Content)
		s.need(len(packages) == 19, "%d packages, want nineteen", len(packages))
		s.must(uigFigures(s.body, packages, s.record(uigWin).output, s.record(uigWSL).output))
	})
}

// uigFigures compares the PR's Coverage figures list with the records' own lines.
func uigFigures(body string, packages, win, wsl []string) error {
	figure := func(out []string, pkg string) string {
		got := uigNoFigure
		for _, l := range out {
			if rest, ok := strings.CutPrefix(l, "coverage: "+uigModule+uigInternal+pkg+" "); ok {
				got = strings.TrimSpace(rest)
			}
		}
		return got
	}
	_, list, _ := strings.Cut(body, "## Coverage figures (P-258)")
	list, _, _ = strings.Cut(list, "\n## ")
	n := 0
	for l := range strings.Lines(list) {
		if strings.HasPrefix(l, "| `") {
			n++
		}
	}
	var errs []error
	for _, p := range packages {
		want := fmt.Sprintf("| `%s` | %s | %s |", p, figure(win, p), figure(wsl, p))
		if !strings.Contains(list, want) {
			errs = append(errs, fmt.Errorf("the list has no row %s", want))
		}
	}
	if n != len(packages) {
		errs = append(errs, fmt.Errorf("the list has %d rows, want %d", n, len(packages)))
	}
	return errors.Join(errs...)
}

func (s *uigState) blankCells(steps string) {
	for _, step := range strings.Split(steps, ", ") {
		stage, _, _ := strings.Cut(step, ".")
		doc, err := plpShow(s.head, uigStage+"DH-S-"+stage+".md")
		s.must(err)
		rows := uigTable(string(doc), "Step", step)
		if len(rows) != 1 || rows[0]["Commit"] != "" {
			s.tb.Errorf("step %s has the rows %v, want one with a blank Commit", step, rows)
		}
	}
}

func InitializeScenario_senders_uploads_importer_and_updater_upload_import_and_update_guarded_rehearsal(ctx *godog.ScenarioContext) {
	s := &uigState{pcgState: pcgState{cpjState: cpjState{woiState: woiState{tb: &pfoTB{TB: pcgOuterT}}}}}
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
	with2 := func(expr string, f func(a, b string)) {
		ctx.Step(expr, func(a, b string) error { return s.tb.run(func() { f(a, b) }) })
	}

	step("a session root with one format-4 session and one older file by their headers, and a scratch home", s.sessions)
	step("an upload endpoint with a test account behind a capturing TLS proxy", s.endpoint)
	with(`^(DH-E-STORE-3) runs$`, s.runs)
	step("DH-E-VIEW-4 runs on Linux", s.uploads)
	step("it passed for the dsh of this checkout and nothing was skipped", s.passedHere)
	step("the format-4 session was listed once with its events, and importing again added none", s.imports)
	with(`^the older file was refused whole with "([^"]+)"$`, s.refused)
	step("the listings of the home before and after the import are in the output", s.listings)
	with2(`^without the provided service the committed row of (\S+) reads "([^"]+)" as a rehearsal$`, s.dropped)

	step("every prompt sent from the page reached the model", s.promptsArrived)
	step("the capture holds no request to the endpoint before the consent", s.beforeConsent)
	step("after the consent it holds exactly the confirmed records, those after the kill from the recorded watermark on", s.afterConsent)
	with(`^the upload ended "([^"]+)" after the restart$`, s.ended)
	step("the planted value is masked in every record that left the machine", s.masked)

	with2(`^a feed of N "([^"]+)" and N\+1 "([^"]+)" built from this checkout and signed with the test key$`, s.feed)
	step("DH-E-ELECTRONUPDATER-2 runs on Linux", func() { s.onLinux("DH-E-ELECTRONUPDATER-2", "update") })
	step("DH-E-WEBAPP-3 runs on Linux with the second browser at another network address", s.secondDevice)
	step("it passed on Linux and nothing was skipped", s.passedLinux)
	step("the program was N's before the update and is N+1's after it, by checksum", s.replaced)
	step("the tampered archive, the foreign key and the read-only copy were each refused", s.refusals)
	with(`^the scenario's own checks cover "([^"]+)"$`, s.checks)

	with(`^the sealed record of the hosted Windows run at "([^"]+)"$`, s.windowsRecord)
	step("the product and the scenario's test are the same at that commit and at the merge", s.sameCode)
	with2(`^the record passed on windows/amd64 with N "([^"]+)" and N\+1 "([^"]+)" and two different checksums$`, s.windowsPassed)
	ctx.Step(mapcLit("the committed rows of DH-E-ELECTRONUPDATER-2 read"), s.updaterRows)

	step(`DH-S-48 closed and six in-memory DH-S-50 records marked "counted" whose other scenarios pass, each with a counted passed wsl row naming a batch 50.9u record`, s.sixRecords)
	ctx.Step(mapcLit("on lane windows the records hold"), s.windowsLane)
	step(`GuardedBatchState runs for M5GuardedBatches "50.9" on each`, s.states)
	ctx.Step(mapcLit("the states are"), s.statesAre)

	with(`^the committed DH-S-50 record and the sealed 50\.9 runner record at "([^"]+)"$`, s.committedRecord)
	step("harness-gate checks the harness:DSH-M5 records (C238)", s.recordsHold)
	with(`^the row of DH-E-STORE-4 reads "([^"]+)" in both and nothing of it was started$`, s.policyRow)
	step("the record is accepted as a rehearsal, which never completes batch 50.9", s.neverCounts)

	step("Stage 3.8's pull request and its final evidence commit E, read with gh and git", s.pullRequest)
	ctx.Step(mapcLit("its lanes block names for each stage the merge commit of its pull request, an ancestor of E"), s.sevenLines)
	step("both lane records name E, are sealed and qualify under P-194 (1)", s.qualify)
	ctx.Step(mapcLit("the Coverage figures list gives each record's own figure for the nineteen packages of P-258 (2)"), s.coverage)
	with(`^the Commit cells of steps "([^"]+)" are blank at the pull request's head$`, s.blankCells)
}

func TestE2E_senders_uploads_importer_and_updater_upload_import_and_update_guarded_rehearsal(t *testing.T) {
	pcgOuterT = t
	pcgBins, pcgRuns, pcgSeen = map[string]string{}, map[string]*pcgRun{}, nil
	uigBuiltOnce.dir = ""
	var err error
	if woiKW, err = woiKeywords(uigFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	if pcgTmp, err = os.MkdirTemp("", "uig-"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pfoPoll(func() bool { return os.RemoveAll(pcgTmp) == nil }); err != nil {
			t.Errorf("removing %s: %v", pcgTmp, err)
		}
	})
	suite := godog.TestSuite{
		Name:                "senders_uploads_importer_and_updater_upload_import_and_update_guarded_rehearsal",
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_upload_import_and_update_guarded_rehearsal,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"senders_uploads_importer_and_updater_upload_import_and_update_guarded_rehearsal.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace; godog's own report would repeat it out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the upload, import and update guarded rehearsal scenarios failed")
	}
}

// ---- The judges refuse false evidence ------------------------------------------

func TestUigAProvidedServiceIsNotUsedFromAnotherSystemAsLinux(t *testing.T) {
	if err := uigLinuxHost("linux"); err != nil {
		t.Errorf("linux: %v", err)
	}
	for _, goos := range []string{"windows", "darwin"} {
		if err := uigLinuxHost(goos); err == nil || !strings.Contains(err.Error(), "fail (preflight: service:linux-wsl)") {
			t.Errorf("%s: %v, want a failed preflight", goos, err)
		}
	}
}

func TestUigAnUploadThatDidNotResumeIsRefused(t *testing.T) {
	out := func(previewed, before, after, mark int) string {
		return fmt.Sprintf("evidence: uploads captured after consent: %d previewed, %d before the kill, %d after the restart\n"+
			"evidence: upload log: watermark at the kill covers %d records; after the restart delivered through [a], ended [completed]\n", previewed, before, after, mark)
	}
	if _, err := uigUploads(out(9, 3, 7, 2)); err != nil {
		t.Errorf("a resume behind the watermark: %v", err)
	}
	for name, o := range map[string]string{"nothing resumed": out(9, 3, 0, 2), "one lost": out(9, 3, 5, 3), "all sent before the kill": out(9, 9, 1, 8),
		"no watermark": out(9, 1, 9, 0), "all sent again": out(9, 3, 9, 3), "no counts": ""} {
		if got, err := uigUploads(o); err == nil {
			t.Errorf("%s is accepted: %s", name, got)
		}
	}
}

func TestUigALaneRecordWithAnotherFailureIsRefused(t *testing.T) {
	record := func(change func(*plpRecord)) *plpRecord {
		r := &plpRecord{header: map[string]string{"commit": uigE, "tree": "clean"}, exit: "1"}
		for i, g := range strings.Fields("gofmt vet staticcheck modules test coverage trace scenario-index x budget harness-replay cross-compile vulncheck self") {
			r.output = append(r.output, fmt.Sprintf("harness-gate: gate %d/14 %s -- x", i+1, g))
			switch g {
			case "coverage":
				r.output = append(r.output, "harness-gate: FAIL coverage (1s)", uigModule+"src/harness/internal/ui/entries: 83.7% < 85% of statements")
			case "budget":
				r.output = append(r.output, "--- FAIL: "+uigBudget+" (1s)", "  p95 = 4s over 17 searches, over the budget of 3s", "harness-gate: FAIL budget (1s)")
			}
		}
		change(r)
		return r
	}
	same := func(*plpRecord) {}
	if _, err := uigQualifies(record(same), nil, true); err != nil {
		t.Errorf("the qualifying record: %v", err)
	}
	add := func(l ...string) func(*plpRecord) { return func(r *plpRecord) { r.output = append(r.output, l...) } }
	for name, c := range map[string]struct {
		change  func(*plpRecord)
		diff    []string
		windows bool
	}{
		"a changed package under its floor": {same, []string{"src/harness/internal/ui/entries/a.go"}, true},
		"a missed budget on Linux":          {same, nil, false},
		"a failed test":                     {add("--- FAIL: TestX (1s)", "harness-gate: FAIL self (1s)"), nil, true},
		"a gate with no reason":             {add("harness-gate: FAIL self (1s)"), nil, true},
		"a gate missing":                    {func(r *plpRecord) { r.output = r.output[1:] }, nil, true},
		"another commit":                    {func(r *plpRecord) { r.header["commit"] = uigMerge }, nil, true},
		"exit 0 with failed gates":          {func(r *plpRecord) { r.exit = "0" }, nil, true},
	} {
		if got, err := uigQualifies(record(c.change), c.diff, c.windows); err == nil {
			t.Errorf("%s is accepted: %s", name, got)
		}
	}
}

func TestUigACoverageListThatDiffersIsRefused(t *testing.T) {
	win := []string{"coverage: " + uigModule + uigInternal + "boot 80.1%", "coverage: DEBT " + uigModule + uigInternal + "x/browsermcp held to 1%"}
	list := func(rows string) string { return "## Coverage figures (P-258)\n\n" + rows + "\n## Next\n" }
	const boot, other = "| `boot` | 80.1% | no figure in this record |\n", "| `x/browsermcp` | no figure in this record | no figure in this record |\n"
	packages := []string{"boot", "x/browsermcp"}
	if err := uigFigures(list(boot+other), packages, win, nil); err != nil {
		t.Error(err)
	}
	for name, rows := range map[string]string{"a row missing": boot, "another figure": strings.Replace(boot, "80.1", "85.0", 1) + other, "a row too many": boot + other + "| `y` | 1% | 1% |\n"} {
		if uigFigures(list(rows), packages, win, nil) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

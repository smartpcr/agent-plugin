//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
)

// The judges of this suite's committed texts and files refuse what they should.
func TestSpeechEvidenceJudgesRefuse(t *testing.T) {
	const id = "62070f80708ba642b370f7c327f1d3557bf1d027"
	same, covered := [2]string{id, id}, "covered by review 6488706007"
	after := "of `" + spdSquash + "`: " + id + " and " + id + "; " + covered
	covers := func(ids [2]string) func(string) error {
		return func(b string) error { return spdCovers(b, covered, spdSquash, ids) }
	}

	review := "- `" + strings.Join(spdReviewed, "`\n- `") + "`\n\nItems, each in full:\n\n1. A\n2. B\n3. C\n4. D\n5. E\n6. F\n\nForge's review crew reviews the same. No human sign-off is asked for.\n"

	blobs := []string{"aaa", "bbb", "ccc"}
	audit := "One run.\n\n```\n$ git rev-parse HEAD\n" + spdE + "\n$ git status --porcelain\n"
	for i, f := range spdAuditFiles {
		audit += fmt.Sprintf("$ git rev-parse HEAD:%s\n%s\n", f, blobs[i])
	}
	audit += "$ GOWORK=off go -C src/harness test '-tags=e2e' -count=1 -v -run '^" + spdAuditTest + "$' ./test/e2e/harness-DSH-M3/\n" +
		"2 scenarios (2 passed)\n--- PASS: " + spdAuditTest + " (0.14s)\nok  \tx/test/e2e/harness-DSH-M3\t0.6s\n```\nexit: 0\n"
	audited := func(b string) error {
		if err := spdAuditStart(b, blobs); err != nil {
			return err
		}
		return spdAuditPassed(b)
	}

	held := "  - *Without it:* `TestRemoveHomeWaitsForAHeldDatabase`, run once with its `removeHome` call left out, exits 1:\n\n    ```\n" +
		"    temphome.go:27: temphome: removing C:\\home: in use\n    --- FAIL: TestRemoveHomeWaitsForAHeldDatabase (4.01s)\n    ```\n"

	clip := string(wave.Silence(time.Second))
	clipHolds := func(b string) error { return spdClipHolds([]byte(b)) }

	launch := "7. Windows on `" + spdE + "`, E, stamp `20261230T0303Z`, built from `main` `032ce67e`. **A run, attempt 1 of 3; ended, `exit 1`.**\n" +
		"   - `invocation: E:\\s65-launcher-032ce67e-i34\\g.exe lanerun --ticket b54c8a7-win --stand 1440m --hold 400m --log E:\\lanerun-win-b54c8a7-20261230T0303Z.txt -- C:\\7\\pwsh.exe -File E:\\s65-b54c8a7-w1\\tools\\harness-gate\\lanes\\win.ps1`\n" +
		"   - `started 2026-12-30T03:03:15Z`. `ended 2026-12-30T05:46:14Z (seal)`; `lanerun: exit 1`; `sha256: " + cccSum("x") + "`, seal valid.\n" +
		"   - Run log, to be filed as `lanerun-win-b54c8a7-20261230T0405Z.txt`.\n"
	launched := func(b string) error { _, err := spdLaunchOf(b); return err }

	ran, _ := spdLaunchOf(launch)
	filed := "lanerun: build 032ce67ecbcd\nlanerun: command \"C:\\\\7\\\\pwsh.exe\" -File E:\\s65-b54c8a7-w1\\tools\\harness-gate\\lanes\\win.ps1\nlanerun: exit 1\n"
	ran.seal = cccSum(filed)
	// Sealed after the change too, with the launch quoting the new seal.
	ranAs := func(b string) error {
		l := ran
		l.seal = cccSum(b)
		return l.ranAs(b + "sha256: " + l.seal + "\n")
	}
	short := func(b string) error {
		if !spdSameHead(b+" The whole entry is in a comment.", strings.SplitN(launch, "\n", 2)[0]) {
			return errors.New("another heading")
		}
		return nil
	}

	// A PR whose description and evidence comment are the two halves of b.
	afterHead := "### " + spdAfterMerge
	inComment := func(b string) error {
		body, comment, _ := strings.Cut(b, "\n====\n")
		c := spdComment{id: "7", pointer: spdLineOf(body, "Evidence comment "), Issue: "x/issues/913", Body: comment}
		_, err := spdPRText{Body: body, comments: []spdComment{c}}.block(spdAfterMerge)
		return err
	}
	mergedAs := func(b string) error {
		var pr spdPRText
		if err := spdJSON(b, &pr); err != nil {
			return err
		}
		return spdMergedAs(pr)
	}
	tokens := []string{"abc123", "def456"}
	silent := func(b string) error { return spdSilent(b, tokens) }
	posted := func(b string) error { _, err := spdPostsHold("reviews", b, tokens); return err }

	log := "lanerun: build " + spdE + "\nlanerun: lock C:\\ProgramData\\dsh-lanes\\lanes.lock\nlanerun: stand 24h0m0s\nlanerun: acquired after 0.1 s\nlanerun: exit 1\n"
	// The seal is made after the change, so that only the change is refused.
	stood := func(b string) error { return spdStood(b + "sha256: " + cccSum(b) + "\n") }

	names := []string{"a/x.go", "b/y.go"}
	merged := func(b string) error { return spdMerged(b, names) }

	first := time.Date(2026, 12, 30, 4, 5, 38, 0, time.UTC)
	checks := "each exits 0. (r1): `TestSpawns`, `TestNoSpawnOutsideSubprocess`. (r3): `TestCatalogueAndBody`. `internal/boot/catalog 1s`, `tools/catalog 9s`, `internal/cli/output 2s`, `internal/ui/msg 0s`, " +
		"`internal/ui/settings 1s`. `TestServerThatStopsReadingCannotHoldTheClient`: three `--- PASS:` lines. `2 scenarios (2 passed)`. Windows `--- PASS: TestLaneDictationIntoTheComposer`; " +
		"WSL, clean ext4 checkout, `--- PASS: TestLaneDictationIntoTheComposer`. `TestPreflightReadsASlowVersionAgain`.\n" +
		"  ```text\n  commit: " + spdE + "\n  tree: clean\n  run: go test -run '^TestS17InputsValueShapes$' .\n  --- PASS: TestS17InputsValueShapes (3.42s)\n  exit: 0\n  ended: 2026-12-30T02:57:41Z\n  ```\n"
	checked := func(b string) error { return spdChecks(b, first) }

	seal := func(b string) string { return b + "sha256: " + cccSum(b) + "\n" }
	old := seal("a http://127.0.0.1:1/?token=abc123 b\n")
	landed := seal("a http://127.0.0.1:1/?token=[launch token redacted, P-250 (4) (6)] b\n")
	record := spdRedaction{"r.txt", 1, cccSum(old), cccSum(landed), spdSealed(old), spdSealed(landed)}
	redacted := func(b string) error {
		r := record
		r.after = cccSum(b)
		_, err := r.redacted(old, b)
		return err
	}

	listed := func(b string) error {
		if !spdListed(b, "win-38869fa-20261229T1547Z.txt", []string{"f41108ab"}) {
			return errors.New("not listed")
		}
		return nil
	}

	pointer := func(b string) error {
		if c := (spdComment{id: "7", pointer: b, Issue: "x/issues/913", Body: "### A\n\ntext"}); !c.fits() {
			return errors.New("broken")
		}
		return nil
	}

	for _, c := range []struct {
		name  string
		judge func(string) error
		good  string
		bad   [][2]string // what to replace in good, and with what
	}{
		{"after the merge", covers(same), after, [][2]string{{covered, "not approved"}, {covered, covered + ", replaced by review 1"}, {"6488706007", "6486983944"}, {" and " + id, ""}, {spdSquash, spdHead}}},
		{"security review", spdReviewBlock, review, [][2]string{{"- `x/speech`\n", ""}, {"6. F\n", ""}, {"Forge's review crew", "Someone"}, {"No human sign-off is asked for.", "Sign-off by a person."}}},
		{"audit", audited, audit, [][2]string{{spdE, spdHead}, {"--porcelain\n", "--porcelain\n M a.go\n"}, {"bbb", "bbc"}, {"-count=1", "-count=2"},
			{"2 passed", "1 passed, 1 skipped"}, {"--- PASS: ", "    --- PASS: "}, {"ok  \t", "FAIL\t"}, {"2 scenarios", "panic: x\n2 scenarios"}, {"exit: 0", "exit: 1"}}},
		{"held home", spdHeldHome, held, [][2]string{{"temphome: removing", "removing"}, {"--- FAIL", "--- PASS"}, {"left out", "kept"}}},
		{"clip", clipHolds, clip, [][2]string{{"RIFF", "RIFX"}, {"\x80\x3e\x00\x00", "\x40\x1f\x00\x00"}, {"data", "junk"}, {clip, string(wave.Silence(2100 * time.Millisecond))}, {clip, clip[:len(clip)-2]}}},
		{"launch", launched, launch, [][2]string{{"--stand 1440m", "--stand 60m"}, {" --stand 1440m", ""}, {"--hold", "--wait 0s --hold"}, {"0303Z", "0304Z"}, {"attempt 1 of 3", "attempt 2 of 3"}, {" (seal)", " (first look without it)"},
			{"seal valid", "seal does not match"}, {"T05:46", "T02:46"}, {"Run log, to be", "Not to be"}, {"built from", "built, no further try, from"},
			{"Windows on", "WSL on"}, {"on `" + spdE, "on `" + spdHoldE}, {"on `" + spdE, "on `" + spdHead}, {"on `" + spdE + "`", ""}, {"`main` `032ce67e", "`main` `9e2bb972"},
			{"--ticket b54c8a7-win", "--ticket b54c8a7-wsl"}, {"--ticket b54c8a7", "--ticket 38869fa"}, {"E:\\lanerun-win", "E:\\lanerun-wsl"}, {"E:\\lanerun-win-b54c8a7", "E:\\lanerun-win-38869fa"},
			{"s65-b54c8a7-w1", "s65-38869fa-w1"}, {"pwsh.exe", "wsl.exe"}, {"filed as `lanerun-win", "filed as `lanerun-wsl"}, {"filed as `lanerun-win-b54c8a7", "filed as `lanerun-win-38869fa"}, {"20261230T0405Z", "20261230T0547Z"}}},
		{"launch log", ranAs, filed, [][2]string{{"s65-b54c8a7", "s65-38869fa"}, {"pwsh.exe", "wsl.exe"}, {"build 032ce67e", "build 9e2bb972"}, {"lanerun: command", "lanerun: commands"}}},
		{"short entry", short, strings.SplitN(launch, "\n", 2)[0], [][2]string{{"Windows", "WSL"}, {spdE, spdHoldE}, {"exit 1", "exit 0"}}},
		{"block in its comment", inComment, "text\n\nEvidence comment 7: " + afterHead + "\n====\n" + afterHead + "\n\nids", [][2]string{{"text\n", "text\n" + afterHead + "\n\nids\n"},
			{"\n====\n" + afterHead, "\n====\nids"}, {"\n====\n", "\n====\nSee:\n"}, {"comment 7", "comment 8"}, {"\n\nids", "\n\nids\n\n### Other\n"}, {"\n====\n", "\n\n"}}},
		{"merge commit", mergedAs, `{"state":"MERGED","mergeCommit":{"oid":"` + spdSquash + `"}}`, [][2]string{{spdSquash, spdHead}, {"MERGED", "OPEN"}, {`{"oid":"` + spdSquash + `"}`, "null"}}},
		{"this run's output", silent, "Scenario: x\n  -> done.\n", [][2]string{{"x", "http://127.0.0.1/?token=abc123"}, {"done.", "error: def456"}, {"x", "http://127.0.0.1/?token=other-host"}, {"x", "http://127.0.0.1/?a=b&token=other-host"}}},
		{"posts on the PR", posted, `[[{"id":7,"body":"one"},{"id":8,"body":"two"}],[{"id":9,"body":"three"}]]`, [][2]string{{"one", "x abc123"}, {"two", "def456"}, {"three", "?token=abc123"}, {"]]", ""}}},
		{"launcher log", stood, log, [][2]string{{"stand 24h0m0s\n", "queue head none\nlanerun: stand 24h0m0s\n"}, {"stand 24h0m0s", "stand 1h0m0s"}, {"lanerun: acquired after 0.1 s\n", ""}, {"exit 1", "exit 123"},
			{"lanerun: exit 1", "lanerun: set-up error: x\nlanerun: exit 1"}, {"lanerun: exit 1\n", ""}, {"lanerun: build " + spdE + "\n", ""}}},
		{"merge", merged, "0123\na/x.go\nb/y.go\n\nAuto-merging c/z.go\n", [][2]string{{"b/y.go\n", ""}, {"b/y.go\n\n", "\nb/y.go\n"}, {"0123\na/x.go", "a/x.go"}}},
		{"checks on E", checked, checks, [][2]string{{"clean\n", "dirty\n"}, {"  --- PASS: TestS17", "  --- FAIL: TestS17"}, {"02:57:41", "05:57:41"}, {"exit: 0", "exit: 1"}, {spdE, spdHead}, {"(r3)", "(r4)"}, {"each exits 0", "each ran"}}},
		{"redaction", redacted, landed, [][2]string{{"a http", "b http"}, {"[launch token", "[a token"}, {"sha256: ", "sha256: 0"}, {" b\n", " b\r\n"}}},
		{"listed", listed, "run: `interrupted, 1 of 3 attempts of 38869fa0`. `started 2026-12-29T15:47:49Z`, filed in f41108ab", [][2]string{{"of 38869fa0", "of 48869fa0"}, {"15:47", "15:48"}, {"f41108ab", "it"}, {". `started", ".\n`started"}}},
		{"lane proof", spdProof, "Both `qualifying` records on the evidence commit in force are the lane proof. x is not lane proof, y is no lane proof.", [][2]string{{"x is not", "x is"}, {"Both", "The"}, {"y is no", "y is the"}}},
		{"pointer", pointer, "Evidence comment 7: ### A", [][2]string{{"### A", "### A, and more"}, {"### A", "### "}, {"7", "8"}}},
	} {
		if err := c.judge(c.good); err != nil {
			t.Errorf("%s: the sound one is refused: %v", c.name, err)
		}
		for _, b := range c.bad {
			if text := strings.Replace(c.good, b[0], b[1], 1); text == c.good || c.judge(text) == nil {
				t.Errorf("%s: with %q for %q it is accepted, or unchanged", c.name, b[1][:min(40, len(b[1]))], b[0][:min(40, len(b[0]))])
			}
		}
	}
	if spdSealed(landed) == "" || spdSealed(strings.TrimSuffix(landed, "\n")) == "" || spdSealed(landed+"x\n") != "" || spdSealed("x"+landed) != "" {
		t.Error("seal: a valid one is refused, or a wrong one accepted")
	}
	if spdCovers(after, covered, spdHead, same) == nil || spdCovers(after, covered, "", same) == nil {
		t.Error("after the merge: a block on another commit than GitHub's is accepted")
	}
	if err := ran.ranAs(filed + "sha256: " + ran.seal + "\n"); err != nil || ran.ranAs(filed+"x\nsha256: "+cccSum(filed+"x\n")+"\n") == nil {
		t.Errorf("launch log: the seal it quotes is not compared: %v", err)
	}
	if err := silent("abc123"); err == nil || strings.Contains(err.Error(), "abc123") {
		t.Errorf("this run's output: the refusal quotes the token: %v", err)
	}
	if err := posted(`[[],[{"id":9,"body":"abc123"}]]`); err == nil || !strings.Contains(err.Error(), "reviews: 9 holds launch token 1 ") || strings.Contains(err.Error(), "abc123") {
		t.Errorf("posts on the PR: the refusal lacks the post's id or the token's number, or quotes the token: %v", err)
	}
	if covers([2]string{id, "0" + id[1:]})(after) == nil || covers([2]string{})(after) == nil {
		t.Error("after the merge: ids that differ or are empty are accepted")
	}
}

// spdLineOf is text's first line that starts with key, whole.
func spdLineOf(text, key string) string {
	for l := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(l, key) {
			return l
		}
	}
	return ""
}

// What the suite, the log package and standard error print is in the copy, and
// a second start keeps the first part.
func TestSpeechOutputIsKept(t *testing.T) {
	var p spdTee
	if err := p.start(); err != nil {
		t.Fatal(err)
	}
	fmt.Println("one")
	fmt.Fprintln(os.Stderr, "two")
	first, err := p.sofar()
	if err != nil {
		t.Fatal(err)
	}
	log.Print("three")
	fmt.Print("http://127.0.0.1:1/?token=not-a-real-one end")
	all := p.stop()
	fmt.Println()
	if first != "one\ntwo\n" || !strings.HasPrefix(all, first) || !strings.HasSuffix(all, "three\nhttp://127.0.0.1:1/?token="+spdRedacted+" end") {
		t.Errorf("kept %q, then %q", first, all)
	}
	if err := spdSilent(all, nil); err != nil {
		t.Error(err)
	}
}

// The scenario that reads this run's output finds its own title at the start of
// the output, when it runs alone, or of a later line, and nowhere else.
func TestSpeechOwnTitleIsFound(t *testing.T) {
	const title = "Scenario: Every pointer on the PR fits its comment"
	for _, c := range []struct {
		name, printed string
		want          bool
	}{
		{"at the start", title + "\n  -> done.\n", true},
		{"after a line break", "Scenario: x\n  -> done.\n" + title + "\n", true},
		{"empty", "", false},
		{"no title", "Scenario: x\n  -> done.\n", false},
		{"in the middle of the first line", "x " + title + "\n  -> done.\n", false},
		{"in the middle of a later line", "Scenario: x\n  " + title + "\n", false},
	} {
		if got := spdOwnTitle(c.printed); got != c.want {
			t.Errorf("%s: found is %t, want %t", c.name, got, c.want)
		}
	}
}

// A step's error reaches the log through godog, not through the copy.
func TestSpeechStepErrorsHoldNoToken(t *testing.T) {
	plain := errors.New("exit code 1")
	if spdQuiet(nil) != nil || spdQuiet(plain) != plain {
		t.Error("an error without a token is changed")
	}
	got := spdQuiet(errors.New("open http://127.0.0.1:1/?token=not-a-real-one\nFAIL")).Error()
	if want := "open http://127.0.0.1:1/?token=" + spdRedacted + "\nFAIL"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

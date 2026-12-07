//go:build scenario

package scenarios

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// rcProbeEnv makes a re-exec of this test binary the stand-in candidate of
// TestRCCrashKillsTheCandidateNotItsTerminal: started on a terminal
// (startDshOnTerminal), it writes a runtime record with its own pid into the
// home the variable names and waits, as dsh web does.
const rcProbeEnv = "DSH_SCENARIO_RC_HOST_PROBE"

func init() {
	// The terminal host (and the Windows console host before it) carries
	// rcProbeEnv on with terminalHostEnv; only the process it starts is the probe.
	if home := os.Getenv(rcProbeEnv); home != "" && os.Getenv(terminalHostEnv) == "" && helperRole == nil {
		helperRole = func() int { return rcHostProbe(home) }
	}
}

func rcHostProbe(home string) int {
	rec := fmt.Sprintf(`{"origin":"http://127.0.0.1:1","pid":%d}`, os.Getpid())
	if err := os.MkdirAll(filepath.Join(home, "run"), 0o700); err != nil {
		return 125
	}
	if err := os.WriteFile(filepath.Join(home, "run", "web-probe.json"), []byte(rec), 0o600); err != nil {
		return 125
	}
	<-time.After(2 * time.Minute)
	return 0
}

// TestRCCrashKillsTheCandidateNotItsTerminal checks that the DH-E-WEBAPP-2
// crash (rcCrash) kills the process its runtime record names -- the candidate
// the terminal host started -- not the terminal host startDshOnTerminal reports.
func TestRCCrashKillsTheCandidateNotItsTerminal(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	h := startDshOnTerminal(t, []string{rcProbeEnv + "=" + home}, self)
	wrapper := h.pid()
	killed := rcCrash(t, h, home)
	if killed == wrapper {
		t.Fatalf("rcCrash killed the terminal host (pid %d)", wrapper)
	}
	if pidAlive(t, killed) {
		t.Errorf("the candidate (pid %d) still runs", killed)
	}
}

// TestRCSeqsCatchOmissions checks the stream-completeness oracle of
// DH-E-WEBAPP-2 and DH-E-GOUISTACK-4 against a persisted log 3..7, for a page
// drawn with nothing (after 2) or up to seq 4.
func TestRCSeqsCatchOmissions(t *testing.T) {
	want := []int64{3, 4, 5, 6, 7}
	for _, c := range []struct {
		name  string
		after int64
		got   []int64
		whole bool
		err   string
	}{
		{"whole", 2, []int64{3, 4, 5, 6, 7}, true, ""},
		{"a start while streaming", 2, []int64{3, 4, 5}, false, ""},
		{"missing suffix", 2, []int64{3, 4, 5}, true, "missing at the end"},
		{"missing prefix", 2, []int64{4, 5, 6, 7}, true, "missing before seq 4"},
		{"gap", 2, []int64{3, 4, 7}, false, "[5 6] are missing before seq 7"},
		{"duplicate", 2, []int64{3, 4, 4, 5}, false, "shown twice"},
		{"reordered", 2, []int64{3, 5, 4}, false, "missing before seq 5"},
		{"swapped back", 2, []int64{4, 3}, false, "missing before seq 4"},
		{"never persisted", 2, []int64{3, 4, 9}, false, "never persisted"},
		{"empty", 2, nil, false, "no seq is streamed"},
		{"drawn to 4, the rest streamed", 4, []int64{5, 6, 7}, true, ""},
		{"drawn to 4, missing prefix", 4, []int64{6, 7}, true, "[5] are missing before seq 6"},
		{"drawn to 4, missing suffix", 4, []int64{5, 6}, true, "[7] are missing at the end"},
		{"drawn to 4, a drawn seq streamed again", 4, []int64{4, 5, 6, 7}, true, "streamed again"},
		{"drawn past the log", 9, []int64{}, true, "never persisted"},
	} {
		err := rcSeqs(want, c.after, c.got, c.whole)
		switch {
		case c.err == "" && err != nil:
			t.Errorf("%s %v: %v", c.name, c.got, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s %v: error %v, want one containing %q", c.name, c.got, err, c.err)
		}
	}
	if rcSeqs(nil, -1, []int64{1}, false) == nil {
		t.Error("an empty persisted log is accepted")
	}
}

// TestRCZoneScenariosRunOnTheCleanVM checks that DH-E-UTIL-3 and DH-E-JOBS-6
// run on the clean VM: from the controller only ssh and scp to its alias, the
// candidate and this binary shipped and hash-checked there, run.cmd running the
// one test against the VM's candidate, and the directory removed whatever
// happened; a mismatch, a failed or skipped run, or no alias fails.
func TestRCZoneScenariosRunOnTheCleanVM(t *testing.T) {
	const alias, dir, id, test = "cleanwin", "dsh-rc48-0123456789abcdef", "DH-E-UTIL-3", "TestZoneRulesResolveWithoutZoneDatabase"
	bin, self := filepath.Join(t.TempDir(), "dsh.exe"), filepath.Join(t.TempDir(), "scenarios.test.exe")
	for p, data := range map[string]string{bin: "candidate", self: "tests"} {
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	type vm struct {
		calls  [][]string
		files  map[string][]byte
		tamper string // a file whose VM copy differs
		code   int
		out    string
	}
	fake := func(v *vm) rcVMRun {
		v.files = map[string][]byte{}
		return func(_ context.Context, argv ...string) (string, int, error) {
			v.calls = append(v.calls, argv)
			switch last := argv[len(argv)-1]; {
			case argv[0] == "scp":
				name := strings.TrimPrefix(last, alias+":"+dir+"/")
				data, err := os.ReadFile(argv[len(argv)-2])
				if name == v.tamper {
					data = append(data, '!')
				}
				v.files[name] = data
				return "", 0, err
			case slices.Contains(argv, "certutil"):
				sum := sha256.Sum256(v.files[strings.TrimPrefix(argv[len(argv)-2], dir+`\`)])
				h := hex.EncodeToString(sum[:])
				return "SHA256 hash of " + argv[len(argv)-2] + ":\r\n" + strings.ToUpper(h[:8]) + " " + h[8:] + "\r\nCertUtil: -hashfile command completed successfully.\r\n", 0, nil
			case last == dir+`\run.cmd`:
				return v.out, v.code, nil
			}
			return "", 0, nil
		}
	}
	run := func(v *vm, a string) error {
		_, err := rcRemote(context.Background(), fake(v), a, dir, bin, self, id, test, time.Minute, t.TempDir())
		return err
	}

	ok := &vm{out: "=== RUN   " + test + "\n--- PASS: " + test + " (1.00s)\nPASS\n"}
	if err := run(ok, alias); err != nil {
		t.Fatal(err)
	}
	for _, c := range ok.calls {
		if c[0] != "ssh" && c[0] != "scp" {
			t.Errorf("%v ran on the controller", c)
		}
		if c[0] == "ssh" && !slices.Contains(c, alias) {
			t.Errorf("%v does not go to %s", c, alias)
		}
	}
	if string(ok.files["dsh.exe"]) != "candidate" || string(ok.files["scenarios.test.exe"]) != "tests" {
		t.Errorf("the VM holds %q", ok.files)
	}
	script := string(ok.files["run.cmd"])
	for _, w := range []string{`set "DSH_BIN=%~dp0dsh.exe"`, `set "DSH_REQUIRE_SCENARIOS=` + id + `"`, `set "` + rcOnVMEnv + `=1"`, `"-test.run=^` + test + `$"`, "\r\n"} {
		if !strings.Contains(script, w) {
			t.Errorf("run.cmd lacks %q:\n%s", w, script)
		}
	}
	if n := len(ok.calls); n < 2 || !slices.Contains(ok.calls[n-2], dir+`\run.cmd`) || !slices.Contains(ok.calls[n-1], "rmdir") {
		t.Errorf("want run.cmd run on the VM and then its directory removed, got %v", ok.calls)
	}

	for name, v := range map[string]*vm{
		"a tampered candidate": {tamper: "dsh.exe", out: ok.out},
		"a failed run":         {code: 1, out: "--- FAIL: " + test + " (1.00s)\n"},
		"a skipped run":        {out: "--- SKIP: " + test + " (0.00s)\nPASS\n"},
	} {
		err := run(v, alias)
		if err == nil {
			t.Errorf("%s passes", name)
		}
		if n := len(v.calls); n == 0 || !slices.Contains(v.calls[n-1], "rmdir") {
			t.Errorf("%s: the VM's directory is not removed: %v", name, v.calls)
		}
		if v.tamper != "" && slices.ContainsFunc(v.calls, func(c []string) bool { return slices.Contains(c, dir+`\run.cmd`) }) {
			t.Errorf("%s: run.cmd ran", name)
		}
	}
	none := &vm{}
	if err := run(none, ""); err == nil || len(none.calls) != 0 {
		t.Errorf("no alias: error %v after %d calls", err, len(none.calls))
	}

	t.Setenv(rcOnVMEnv, "")
	if n := rcZoneNeeds(); !slices.Contains(n.Env, rcCleanVMEnv) || !slices.Contains(n.Programs, "ssh") {
		t.Errorf("on the controller the zone scenarios do not need the VM: %+v", n)
	}
	t.Setenv(rcOnVMEnv, "1")
	if n := rcZoneNeeds(); slices.Contains(n.Env, rcCleanVMEnv) {
		t.Errorf("on the VM the zone scenarios need the VM again: %+v", n)
	}
}

// TestRCCleanVMRemovesItsDirectoryAfterCancellation checks that the clean VM's
// directory is removed when the scenario's context ends after mkdir -- during
// the transfer or while run.cmd runs -- by an ssh started on a live, bounded
// context of its own, and that the error keeps the cancellation and a failed
// removal both.
func TestRCCleanVMRemovesItsDirectoryAfterCancellation(t *testing.T) {
	const alias, dir, id, test = "cleanwin", "dsh-rc48-0123456789abcdef", "DH-E-UTIL-3", "TestZoneRulesResolveWithoutZoneDatabase"
	bin, self := filepath.Join(t.TempDir(), "dsh.exe"), filepath.Join(t.TempDir(), "scenarios.test.exe")
	for _, p := range []string{bin, self} {
		if err := os.WriteFile(p, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name     string
		cancelAt func(argv []string) bool
		rmFails  bool
	}{
		{"cancelled during the transfer", func(argv []string) bool { return argv[0] == "scp" }, false},
		{"cancelled while run.cmd runs", func(argv []string) bool { return slices.Contains(argv, dir+`\run.cmd`) }, false},
		{"cancelled and the removal fails", func(argv []string) bool { return argv[0] == "scp" }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var removed []error
			var bounded bool
			sent := map[string]string{} // VM file name -> the controller file scp sent
			// run behaves as rcExec: a command cannot start on an ended context,
			// and one running when it ends is killed.
			run := func(ctx context.Context, argv ...string) (string, int, error) {
				if slices.Contains(argv, "rmdir") {
					removed = append(removed, ctx.Err())
					_, bounded = ctx.Deadline()
					if c.rmFails {
						return "Access is denied.", 5, nil
					}
					return "", 0, nil
				}
				if err := ctx.Err(); err != nil {
					return "", 0, err
				}
				if c.cancelAt(argv) {
					cancel()
					return "", -1, nil
				}
				switch last := argv[len(argv)-1]; {
				case argv[0] == "scp":
					sent[strings.TrimPrefix(last, alias+":"+dir+"/")] = argv[len(argv)-2]
				case slices.Contains(argv, "certutil"):
					sum, err := rcFileSHA(sent[strings.TrimPrefix(argv[len(argv)-2], dir+`\`)])
					return sum, 0, err
				}
				return "", 0, nil
			}
			_, err := rcRemote(ctx, run, alias, dir, bin, self, id, test, time.Minute, t.TempDir())
			switch {
			case len(removed) != 1:
				t.Fatalf("rmdir dispatched %d times, want once: %v", len(removed), err)
			case removed[0] != nil || !bounded:
				t.Errorf("rmdir dispatched on an ended or unbounded context (%v, deadline %v)", removed[0], bounded)
			case !errors.Is(err, context.Canceled):
				t.Errorf("the error does not keep the cancellation: %v", err)
			case c.rmFails && !strings.Contains(fmt.Sprint(err), "rmdir "+dir):
				t.Errorf("the error does not keep the failed removal: %v", err)
			}
		})
	}
}

// TestRCZoneReference checks the reference the DH-E-UTIL-3 and DH-E-JOBS-6
// scenarios compare the candidate with, on known 2026 clock changes.
func TestRCZoneReference(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	lh, err := time.LoadLocation("Australia/Lord_Howe")
	if err != nil {
		t.Fatal(err)
	}
	spring, autumn := rcChanges(ny, time.Date(2026, 1, 1, 0, 0, 0, 0, ny))
	if !spring.Equal(time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)) || !autumn.Equal(time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC)) {
		t.Errorf("New York 2026 changes: spring %s, autumn %s", spring.UTC(), autumn.UTC())
	}
	// From December the year-end bound, which changes nothing, is passed over.
	spring, autumn = rcChanges(ny, time.Date(2026, 12, 6, 0, 0, 0, 0, ny))
	if !spring.Equal(time.Date(2027, 3, 14, 7, 0, 0, 0, time.UTC)) || !autumn.Equal(time.Date(2027, 11, 7, 6, 0, 0, 0, time.UTC)) {
		t.Errorf("New York changes after 2026-12-06: spring %s, autumn %s", spring.UTC(), autumn.UTC())
	}
	for _, c := range []struct {
		loc    *time.Location
		hh, mm int
		from   time.Time
		keep   func(time.Month, int) bool
		want   []time.Time
	}{
		// The spring gap has no 02:30; the next days do.
		{ny, 2, 30, time.Date(2026, 3, 7, 12, 0, 0, 0, ny), nil, []time.Time{
			time.Date(2026, 3, 9, 6, 30, 0, 0, time.UTC), time.Date(2026, 3, 10, 6, 30, 0, 0, time.UTC)}},
		// The autumn overlap's 01:30 is its earlier, daylight instant.
		{ny, 1, 30, time.Date(2026, 10, 31, 12, 0, 0, 0, ny), nil, []time.Time{time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)}},
		// A date-pinned rule on the gap day falls to the next year.
		{ny, 2, 30, time.Date(2026, 3, 1, 0, 0, 0, 0, ny), sameDay(time.March, 8), []time.Time{time.Date(2027, 3, 8, 7, 30, 0, 0, time.UTC)}},
		// Lord Howe's half-hour gap (02:00 -> 02:30 on 4 October) has no 02:15.
		{lh, 2, 15, time.Date(2026, 10, 3, 12, 0, 0, 0, lh), nil, []time.Time{time.Date(2026, 10, 4, 15, 15, 0, 0, time.UTC)}},
	} {
		got := rcWall(c.loc, c.hh, c.mm, c.from, len(c.want), c.keep)
		if len(got) != len(c.want) {
			t.Errorf("%s %02d:%02d from %s: %v, want %v", c.loc, c.hh, c.mm, c.from, got, c.want)
			continue
		}
		for i := range got {
			if !got[i].Equal(c.want[i]) {
				t.Errorf("%s %02d:%02d from %s: occurrence %d is %s, want %s", c.loc, c.hh, c.mm, c.from, i, got[i], c.want[i])
			}
		}
	}
	if tokenFree("http://127.0.0.1:1/?token=x") || !tokenFree("http://127.0.0.1:1/sessions/a") {
		t.Error("tokenFree misjudges an address")
	}
}

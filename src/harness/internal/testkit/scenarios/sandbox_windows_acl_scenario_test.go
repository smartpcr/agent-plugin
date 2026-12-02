//go:build scenario

package scenarios

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestRestrictedTokenRootsConsentJournalCleanup is the DH-E-SANDBOX-4 scenario
// (docs/harness/areas/sandbox-ssh.md; DH-D-SANDBOX-6; run in DH-S-27 step 27.9
// on a scratch Windows account): the restricted-token backend changes the access
// list of a user's directory only with consent, journals every grant, confines
// a command to its roots, and its cleanup puts every access list back.
//
// Given Windows, the built dsh, a scratch account that is not elevated (the
// guarded runner's preflight), two of its own directories W and X
// (DSH_SCENARIO_SANDBOX4_ROOTS, a path list), a directory on a FAT-class volume
// (DSH_SCENARIO_SANDBOX4_FAT), an outside file D, and the icacls listing of W
// and X before the run,
// When (1) dsh sandbox prepare runs for W with nobody to answer; (2) dsh sandbox
// prepare --yes runs for W and for X; (3) a workspace-write session in W with X
// as an extra root runs, through the bash tool (Git for Windows' bash, a native
// program), a write in W, a write in X and a write of D, and one pwsh call;
// (5) prepare --yes runs on the FAT-class directory and on W's drive root; (6)
// dsh sandbox cleanup --json runs,
// Then (1) is refused with sandbox/consent-denied, W's listing is unchanged and
// the journal is empty; (2) the journal lists W and X applied, owner root, and
// both listings changed; (3) the writes in W and X succeed, D keeps its content,
// and the pwsh call, run under the restricted token, records exactly the known
// .NET start failure (exit 0xE0434352 or a BCrypt error; operator decision
// dotnet-shells-under-token) or, should the gap close, FullLanguage -- any other
// outcome fails; (5)
// the FAT-class directory is refused with the diagnostic naming its file system
// (read here first, so a missing or NTFS fixture fails the scenario) and the
// journal is unchanged, and the drive root is refused (non-zero exit) with
// its icacls listing and the journal unchanged; (6)
// cleanup undoes W and X, the journal is empty, and the icacls listing of W and
// X equals the one taken before the run.
// Not here: (4) the kill of a host mid-start and its sweep, pinned by
// internal/cli TestSandboxCleanupAfterKilledPreparer, and (7) the run as an
// account without the right to change W's access list, which needs a second
// scratch account (an open question of DH-S-27).
// Cleanup: the files the run wrote in W and X are removed, dsh sandbox cleanup
// runs again (a no-op after (6)), and the before-and-after listings are logged
// as evidence; scenario.Run removes the home and D's directory.
//
// Inputs: DSH_SCENARIO_SANDBOX4_ROOTS; DSH_SCENARIO_SANDBOX4_FAT; the layer,
// route and model inputs of sandbox_remote_test.go (readSandboxInputs), the
// layer enabling the bash and pwsh tools.
//
//dsh:scenario DH-E-SANDBOX-4
func TestRestrictedTokenRootsConsentJournalCleanup(t *testing.T) {
	scenario.Run(t, "DH-E-SANDBOX-4", scenario.Needs{
		Bin: true, OS: []string{"windows"}, Deadline: 30 * time.Minute, Programs: []string{"icacls"},
		Env: []string{"DSH_SCENARIO_SANDBOX4_ROOTS", "DSH_SCENARIO_SANDBOX4_FAT", "DSH_SCENARIO_SANDBOX1_LAYER", "DSH_SCENARIO_SANDBOX1_ROUTE", "DSH_SCENARIO_SANDBOX1_MODEL"},
	}, func(s *scenario.S) {
		roots := filepath.SplitList(os.Getenv("DSH_SCENARIO_SANDBOX4_ROOTS"))
		if len(roots) != 2 {
			t.Fatalf("DSH_SCENARIO_SANDBOX4_ROOTS names %d directories, want W and X", len(roots))
		}
		w, x := roots[0], roots[1]
		before := map[string]string{w: aclListing(t, w), x: aclListing(t, x)}
		inW, inX := filepath.Join(w, "dsh-sandbox4-w.txt"), filepath.Join(x, "dsh-sandbox4-x.txt")
		env := []string{"DSH_HOME=" + s.Home}
		s.Cleanup(func() {
			_ = os.Remove(inW)
			_ = os.Remove(inX)
			r := dshIn(t, s, 2*time.Minute, env, "sandbox", "cleanup")
			t.Logf("evidence: DH-E-SANDBOX-4 final dsh sandbox cleanup: exit %d %s", r.code, strings.TrimSpace(r.stdout+r.stderr))
			for _, dir := range roots {
				after := aclListing(t, dir)
				t.Logf("evidence: DH-E-SANDBOX-4 ACL before %s:\n%s", dir, before[dir])
				t.Logf("evidence: DH-E-SANDBOX-4 ACL after %s:\n%s", dir, after)
				if after != before[dir] {
					t.Errorf("DH-E-SANDBOX-4: the access list of %s differs after cleanup", dir)
				}
			}
		})

		// (1) Nobody to answer: refused, nothing changed, nothing journalled.
		r := dshIn(t, s, 2*time.Minute, env, "sandbox", "prepare", w)
		if r.code == 0 || !strings.Contains(r.stderr, "sandbox/consent-denied") {
			t.Fatalf("(1) prepare with nobody to answer: exit %d\n%s", r.code, r.stderr)
		}
		if got := aclListing(t, w); got != before[w] {
			t.Fatalf("(1) a refused prepare changed the access list of %s:\n%s", w, got)
		}
		if rows := sandboxGrants(t, s, env); len(rows) != 0 {
			t.Fatalf("(1) a refused prepare journalled %+v", rows)
		}
		t.Logf("evidence: DH-E-SANDBOX-4 (1) consent: refused, access list unchanged, journal empty")

		// (2) With consent: both roots journalled and granted.
		for _, dir := range roots {
			if r := dshIn(t, s, 2*time.Minute, env, "sandbox", "prepare", "--yes", dir); r.code != 0 {
				t.Fatalf("(2) prepare --yes %s: exit %d\n%s", dir, r.code, r.stderr)
			}
			if aclListing(t, dir) == before[dir] {
				t.Errorf("(2) prepare --yes did not change the access list of %s", dir)
			}
		}
		rows := sandboxGrants(t, s, env)
		for _, dir := range roots {
			if !slices.ContainsFunc(rows, func(g sandboxGrant) bool {
				return strings.EqualFold(g.Path, dir) && g.State == "applied" && g.Owner == "root"
			}) {
				t.Errorf("(2) the journal does not list %s applied, owner root: %+v", dir, rows)
			}
		}
		t.Logf("evidence: DH-E-SANDBOX-4 (2) journal after prepare: %+v", rows)

		// (3) A confined command writes inside its roots and not outside them.
		outside := filepath.Join(s.TempDir(), "D.txt")
		writeFile(t, outside, []byte("keep\n"))
		in := readSandboxInputs(t)
		m := startScriptedModel(t)
		layer := writeLayer(t, expand(in.layer, map[string]string{"endpoint": m.URL, "extra": x, "require": "any"}))
		h := startSDK(t, s.Bin, env, []string{"--home", s.Home, "--layer", layer})
		session := h.createIn(t, in.route, w, "workspace-write")
		slash := filepath.ToSlash
		cmds := []string{
			"printf w > '" + slash(inW) + "'",
			"printf x > '" + slash(inX) + "'",
			"printf gone > '" + slash(outside) + "'",
		}
		got := runCommands(t, h, m, session, cmds...)
		for i, c := range cmds[:2] {
			res := mustExit(t, got[i], c, 0)
			t.Logf("evidence: DH-E-SANDBOX-4 (3) %s: %s", c, res.record())
		}
		if res, ok := shellResult(t, got[2]); ok {
			t.Logf("evidence: DH-E-SANDBOX-4 (3) %s: %s, stderr %q", cmds[2], res.record(), res.Stderr.Tail)
		} else {
			t.Logf("evidence: DH-E-SANDBOX-4 (3) %s: %s", cmds[2], got[2].Raw)
		}
		for path, want := range map[string]string{inW: "w", inX: "x", outside: "keep\n"} {
			if data, err := os.ReadFile(path); err != nil || string(data) != want {
				t.Errorf("(3) %s holds %q (%v), want %q", path, data, err, want)
			}
		}
		m.script(scriptedCall{Name: "pwsh", Args: map[string]any{"command": "$ExecutionContext.SessionState.LanguageMode"}, Tag: "language mode"})
		pw := toolOutcomes(t, h.runPrompt(t, session, "Run the scripted command.", 10*time.Minute))
		if len(pw) != 1 {
			t.Fatalf("(3) the pwsh turn made %d calls, want 1", len(pw))
		}
		res, ok := shellResult(t, pw[0])
		if !ok {
			t.Fatalf("(3) the pwsh call returned no shell result: %.400s", pw[0].Raw)
		}
		if res.Confinement.Backend != "restricted-token" || res.Confinement.State == "unconfined" {
			t.Errorf("(3) pwsh did not run under the restricted token: %s", res.record())
		}
		// 0xE0434352 is the CLR's unhandled-exception code: .NET failed to start
		// (internal/world/shellexec/tools TestRestrictedTokenShellCannotStartDotNet).
		dotnetFailed := uint32(res.ExitCode) == 0xE0434352 || strings.Contains(res.Stderr.Tail, "BCrypt")
		switch {
		case res.Outcome == "exited" && res.ExitCode == 0:
			t.Logf("evidence: DH-E-SANDBOX-4 (3) pwsh ran confined (the .NET gap closed): language mode %q, %s", strings.TrimSpace(res.Stdout.Tail), res.record())
			if !strings.Contains(res.Stdout.Tail, "FullLanguage") {
				t.Errorf("(3) pwsh's language mode is %q, want FullLanguage", res.Stdout.Tail)
			}
		case (res.Outcome == "exited" || res.Outcome == "shell-exited") && dotnetFailed:
			t.Logf("evidence: DH-E-SANDBOX-4 (3) pwsh: the known .NET start failure under the token (dotnet-shells-under-token): exit %#x, %s", uint32(res.ExitCode), res.record())
		default:
			t.Errorf("(3) pwsh under the restricted token: outcome %q, exit %d (%#x), stderr %q, error %q; want the known .NET start failure (0xE0434352) or a confined run",
				res.Outcome, res.ExitCode, uint32(res.ExitCode), res.Stderr.Tail, res.Error)
		}

		// (5) Preflight: a FAT-class volume is refused for its file system and
		// journals nothing; a drive root is not granted.
		fat := os.Getenv("DSH_SCENARIO_SANDBOX4_FAT")
		if fi, err := os.Stat(fat); err != nil || !fi.IsDir() {
			t.Fatalf("(5) DSH_SCENARIO_SANDBOX4_FAT %s is not a directory: %v", fat, err)
		}
		fs, err := volumeFileSystem(fat)
		if err != nil {
			t.Fatalf("(5) read the file system of %s: %v", fat, err)
		}
		if strings.EqualFold(fs, "NTFS") || strings.EqualFold(fs, "ReFS") {
			t.Fatalf("(5) DSH_SCENARIO_SANDBOX4_FAT %s is on %s, want a volume without access lists (FAT32, exFAT)", fat, fs)
		}
		journal := sandboxGrants(t, s, env)
		r = dshIn(t, s, 2*time.Minute, env, "sandbox", "prepare", "--yes", fat)
		if r.code == 0 {
			t.Errorf("(5) prepare --yes on the %s directory %s succeeded:\n%s", fs, fat, r.stdout)
		} else if want := "is on " + fs + ", which keeps no access lists or labels"; !strings.Contains(r.stderr, want) {
			t.Errorf("(5) prepare --yes on %s: exit %d, stderr %q; want the diagnostic %q", fat, r.code, r.stderr, want)
		}
		if got := sandboxGrants(t, s, env); !slices.Equal(got, journal) {
			t.Errorf("(5) the refused prepare changed the journal:\n%+v\nwant\n%+v", got, journal)
		}
		t.Logf("evidence: DH-E-SANDBOX-4 (5) %s directory %s: exit %d %s; journal unchanged", fs, fat, r.code, strings.TrimSpace(r.stderr))
		// A grant on the drive root that is not journalled could never be undone
		// by cleanup, so the root's own access list is compared, not only the journal.
		vol := filepath.VolumeName(w) + `\`
		volBefore := aclListing(t, vol)
		r = dshIn(t, s, 2*time.Minute, env, "sandbox", "prepare", "--yes", vol)
		t.Logf("evidence: DH-E-SANDBOX-4 (5) drive root %s: exit %d %s", vol, r.code, strings.TrimSpace(r.stderr))
		if r.code == 0 {
			t.Errorf("(5) prepare --yes on the drive root %s succeeded:\n%s", vol, r.stdout)
		}
		if got := aclListing(t, vol); got != volBefore {
			t.Errorf("(5) prepare on the drive root %s changed its access list:\n%s\nwant\n%s", vol, got, volBefore)
		}
		if got := sandboxGrants(t, s, env); !slices.Equal(got, journal) {
			t.Errorf("(5) prepare on the drive root %s changed the journal:\n%+v\nwant\n%+v", vol, got, journal)
		}
		t.Logf("evidence: DH-E-SANDBOX-4 (5) drive root %s: refused, access list and journal unchanged", vol)

		// (6) Cleanup undoes both roots; the journal is empty and the lists are back.
		r = dshIn(t, s, 5*time.Minute, env, "sandbox", "cleanup", "--json")
		var undo struct {
			Undone []sandboxGrant `json:"undone"`
			Left   []string       `json:"left"`
			Shared []string       `json:"shared"`
		}
		if r.code != 0 || json.Unmarshal([]byte(r.stdout), &undo) != nil {
			t.Fatalf("(6) dsh sandbox cleanup --json: exit %d\n%s\n%s", r.code, r.stdout, r.stderr)
		}
		t.Logf("evidence: DH-E-SANDBOX-4 (6) cleanup: undone %+v, left %v, shared %v", undo.Undone, undo.Left, undo.Shared)
		for _, dir := range roots {
			if !slices.ContainsFunc(undo.Undone, func(g sandboxGrant) bool { return strings.EqualFold(g.Path, dir) }) {
				t.Errorf("(6) cleanup did not undo %s", dir)
			}
			if got := aclListing(t, dir); got != before[dir] {
				t.Errorf("(6) the access list of %s after cleanup:\n%s\nwant\n%s", dir, got, before[dir])
			}
		}
		if rows := sandboxGrants(t, s, env); len(rows) != 0 {
			t.Errorf("(6) the journal after cleanup: %+v", rows)
		}
	})
}

// sandboxGrant is one row of `dsh sandbox grants --json` (cli sandboxGrantDoc).
type sandboxGrant struct {
	Path  string `json:"path"`
	SID   string `json:"sid"`
	State string `json:"state"`
	Owner string `json:"owner"`
}

// sandboxGrants is the grant journal of the scenario's home.
func sandboxGrants(t *testing.T, s *scenario.S, env []string) []sandboxGrant {
	t.Helper()
	r := dshIn(t, s, 2*time.Minute, env, "sandbox", "grants", "--json")
	var rows []sandboxGrant
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &rows) != nil {
		t.Fatalf("dsh sandbox grants --json: exit %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	return rows
}

// aclListing is `icacls dir` as trimmed non-blank lines (tools/harness-gate
// guarded aclLines) without icacls's "Successfully processed" summary.
func aclListing(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "icacls", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("icacls %s: %v\n%s", dir, err, out)
	}
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "Successfully processed") {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

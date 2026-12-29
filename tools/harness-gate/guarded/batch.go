package guarded

import (
	"cmp"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// Batch is one guarded step of a harness:DSH-M4 or harness:DSH-M5 build stage (impl.md 27.8 to 52.14):
// the scenarios it runs, the lanes that run it, and what its run checks besides
// the scenarios' own verdicts. "harness-gate guarded --batch <name>" runs one.
type Batch struct {
	// Key is the batch's --batch name when it is not its Step: a step whose
	// scenarios need more than one runner batch has one entry per batch. The entry
	// gate and the closure judge the Step, over the rows of all its batches.
	Key string
	// Step is the impl.md step, for example "27.8"; the entry gate checks the
	// stage's entry line with this step (closure.CheckStageEntryAt).
	Step  string
	Story string
	Stage string
	// IDs are the scenarios the batch runs, in order; each must be indexed under
	// Stage, or be Borrowed.
	IDs []string
	// Borrowed maps an ID the batch runs again to the stage that indexes it: the
	// index lists each scenario once, and impl.md reruns a few in a later
	// stage's batch (35.7 reruns DH-E-STORE-1 in its feedback form, M4-I-7).
	// Lend checks each against the index.
	Borrowed map[string]string
	// Forms maps an ID with more than one scenario test to the one the batch
	// runs: 35.7 runs DH-E-STORE-1 in its feedback form, which files the request
	// through human.feedback, not the takeover form DH-S-16 runs. A batch whose
	// form has no scenario test starts no scenario.
	Forms map[string]string
	Lanes []Lane
	// OnlyOn maps an ID that one of the batch's lanes alone can run to that
	// lane; every other lane neither starts nor requires it. 43.9 runs
	// DH-E-UISET-4 on WSL alone: its plugin must start, and Windows refuses an
	// unenforced start, so a Windows run could only skip it.
	OnlyOn map[string]Lane
	// Environment is the Environment cell of the batch's rows.
	Environment string
	// MacOS is set when impl.md names a macOS run of the batch: its macOS rows are
	// recorded "not run (macos-return-stage)" (D-2, M4-C-3), excluded, not skipped.
	MacOS bool
	// NonElevated is set when the batch runs only from a non-elevated account; the
	// inputs gate refuses an elevated token (whoami /groups).
	NonElevated bool
	// StandardUser is set when the batch runs only as a standard user: the
	// inputs gate refuses an account in BUILTIN\Administrators, even a filtered
	// (deny-only) membership (whoami /groups).
	StandardUser bool
	// CleanMachine is set when the batch installs dsh itself: the inputs gate
	// refuses a machine with dsh on PATH or in the install folder already
	// ("fail (preflight: clean-vm)").
	CleanMachine bool
	// ACLInput names the run-time input listing, by the OS path-list separator,
	// the user's directories whose access-control lists are listed before and
	// after the scenarios; the batch fails when a listing differs (cleanup left an
	// entry). Empty: no ACL listing.
	ACLInput string
	// ACLDirs is the exact number of directories ACLInput must name.
	ACLDirs int
	// SSHHostInput names the run-time input holding the ssh alias of the scratch
	// account, never a hostname. The preflight reaches the account with BatchMode
	// and strict host keys; its home is listed before and after the scenarios and
	// the batch fails when the listings differ (cleanup left files). Empty: no
	// remote account.
	SSHHostInput string
	// Keychain is set when the scenarios store credentials in the OS keychain:
	// the preflight writes, reads and deletes a probe item first
	// (service:os-keychain); a failure is "fail (preflight: os-keychain)".
	Keychain bool
	// SecretScan is set when the run handles real credentials: after the gates,
	// whatever they found, the record is scanned for a known key or token value
	// (M4-C-4, SP-11), and a hit fails it.
	SecretScan bool
	// Provided maps an outside service (its service: name) someone must provide
	// for the run to the IDs that need it. While its input is unset those IDs are
	// recorded dropped and start nothing; the others run (harness:DSH-M5 D-M5-5).
	Provided map[string]ProvidedService
	// CredentialPolicy are IDs of the batch that need a vendor credential the
	// credential policy withholds: they start nothing and are recorded
	// closure.ResultCredentialPolicy (harness:DSH-M5 D-M5-3).
	CredentialPolicy []string
	// Listings maps an ID to the listings its scenario logs as evidence lines
	// ("evidence: <listing>: ..."): scratch plugin directories before and after,
	// a hosted service's authorisations, or ListVersions. A planned ID without one
	// fails.
	Listings map[string][]string
}

// Name is the batch's --batch name: its Key, else its Step.
func (b Batch) Name() string { return cmp.Or(b.Key, b.Step) }

// RecordName fails when evidence, the absolute path under root of the record a batch
// with a Key writes on lane, is not a record a row may name (closure.IsLaneRecord):
// the closure reads the batch and lane from it.
func (b Batch) RecordName(root, evidence string, lane Lane) error {
	if b.Key == "" {
		return nil
	}
	rel, err := filepath.Rel(root, evidence)
	if err != nil || !closure.IsLaneRecord(filepath.ToSlash(rel), b.Stage, b.Key, string(lane)) {
		return fmt.Errorf("batch %s on lane %s writes %s/%s, not %s", b.Key, lane, closure.M5RunsDir, closure.LaneRecord(b.Stage, b.Key, string(lane)), evidence)
	}
	return nil
}

// ScratchListing is the remote command that lists the scratch account's home,
// three levels deep, in a stable order.
const ScratchListing = `cd && find . -mindepth 1 -maxdepth 3 | LC_ALL=C sort`

// FeedbackFormTest is DH-E-STORE-1's feedback form (M4-I-7): two real dsh
// processes on one home, the non-holder filing feedback through human.feedback
// while the holder lives and across its death.
const FeedbackFormTest = "TestTwoProcessesFileFeedbackAcrossATakeover"

// M4Story is the story of the guarded batches.
const M4Story = "harness:DSH-M4"

// Batches are the guarded batches "harness-gate guarded --batch" runs
// (harness:DSH-M4 implementation-plan Stages 3.5 and 3.6; e2e-scenarios.md Phase 5).
var Batches = map[string]Batch{
	"27.8": {
		Step: "27.8", Story: M4Story, Stage: "DH-S-27",
		IDs:         []string{"DH-E-FS-4", "DH-E-CLI-1", "DH-E-CLI-2", "DH-E-VIEW-2"},
		Lanes:       []Lane{WSL, Windows},
		Environment: "scratch home and repository",
		MacOS:       true,
	},
	"27.9": {
		Step: "27.9", Story: M4Story, Stage: "DH-S-27",
		IDs:         []string{"DH-E-SANDBOX-4"},
		Lanes:       []Lane{Windows},
		Environment: "scratch Windows account",
		NonElevated: true,
		ACLInput:    "DSH_SCENARIO_SANDBOX4_ROOTS",
		ACLDirs:     2,
	},
	"28.3": {
		Step: "28.3", Story: M4Story, Stage: "DH-S-28",
		IDs:          []string{"DH-E-SANDBOX-6", "DH-E-FS-5", "DH-E-STORAGE-4"},
		Lanes:        []Lane{WSL},
		Environment:  "E3 ssh scratch account",
		SSHHostInput: "DSH_SSH_HOST_ALIAS",
	},
	// Stage 4.4: two real dsh processes on one ext4 scratch home deliver a due
	// schedule once across the death of its deliverer (e2e-scenarios.md Phase 7).
	"30.8": {
		Step: "30.8", Story: M4Story, Stage: "DH-S-30",
		IDs:         []string{"DH-E-JOBS-2"},
		Lanes:       []Lane{WSL},
		Environment: "scratch home",
	},
	// DH-E-BOOT-3 drives dsh web and the plugin commands on Linux: the WSL lane
	// only (implementation-plan Stage 6.4, step 34.9).
	"34.9": {
		Step: "34.9", Story: M4Story, Stage: "DH-S-34",
		IDs:         []string{"DH-E-BOOT-3"},
		Lanes:       []Lane{WSL},
		Environment: "scratch plugin directory and home",
	},
	// Stage 6.11: the admin commands from a second process beside a live web host
	// on one shared scratch home (DH-E-CLI-4 logs the home before and after).
	"38.4": {
		Step: "38.4", Story: M4Story, Stage: "DH-S-38",
		IDs:         []string{"DH-E-CLI-4"},
		Lanes:       []Lane{WSL, Windows},
		Environment: "shared scratch home",
		MacOS:       true,
	},
	// Stage 8.6: the sidebar and the device keymap in a real Chrome (DSH_BROWSER)
	// on scratch homes: two browser tabs and a second dsh process converge on
	// one session's archive, undo and delete (DH-E-UISIDE-1); a context menu
	// left open while its target changes fails its stale item and says so
	// (DH-E-UIKIT-4). The operator's pinned Chrome runs it after it lands.
	"42.8": {
		Step: "42.8", Story: M4Story, Stage: "DH-S-42",
		IDs:         []string{"DH-E-UISIDE-1", "DH-E-UIKIT-4"},
		Lanes:       []Lane{Windows},
		Environment: "scratch homes and pinned Chrome",
	},
	// Stage 8.8: the settings scenarios in pinned Chrome on scratch homes: a
	// live setting edited from two browsers and a second process resolved by
	// the version rule (DH-E-UISET-1), the settings store under that race
	// (DH-E-STORAGE-5), the plugin page's add, approve and change flow against
	// a signed-in route (DH-E-UISET-4, claude-session) and the providers page
	// (DH-E-UISET-3). The operator's pinned Chrome runs it after it lands. The
	// plugin's process, tool and restart steps need a plugin that starts, which
	// only Linux confines: DH-E-UISET-4 runs on the WSL lane alone.
	"43.9": {
		Step: "43.9", Story: M4Story, Stage: "DH-S-43",
		IDs:         []string{"DH-E-UISET-1", "DH-E-STORAGE-5", "DH-E-UISET-4", "DH-E-UISET-3"},
		Lanes:       []Lane{WSL, Windows},
		OnlyOn:      map[string]Lane{"DH-E-UISET-4": WSL},
		Environment: "scratch homes, pinned Chrome and a signed-in route",
	},
	// Stage 6.6: the credential scenarios on scratch homes over the real OS
	// keychain and a run-time vendor API key (DH-E-LLM-6 on the key route; the
	// vendor-account sign-in probe was withdrawn by DH-ADR-41, step 35.9), and
	// DH-E-STORE-1 again in its feedback form (M4-I-7); the record is
	// secret-scanned (e2e-scenarios.md batch 35.7).
	"35.7": {
		Step: "35.7", Story: M4Story, Stage: "DH-S-35",
		IDs:         []string{"DH-E-STORE-5", "DH-E-HUMAN-3", "DH-E-LLM-6", "DH-E-STORE-1"},
		Borrowed:    map[string]string{"DH-E-STORE-1": "DH-S-16"},
		Forms:       map[string]string{"DH-E-STORE-1": FeedbackFormTest},
		Lanes:       []Lane{WSL, Windows},
		Environment: "scratch homes, OS keychain and vendor API key",
		MacOS:       true,
		Keychain:    true,
		SecretScan:  true,
	},
	// Stage 9.2: the signed release's lifecycle on a clean Windows VM as a
	// standard user: both releases' archives verified against dsh_checksums.txt
	// and the pinned Authenticode identity, installed, upgraded and uninstalled
	// as the operator guide says, the harness home listed before and after
	// (DH-E-ELECTRONBUILDER-2, e2e-scenarios.md batch 46.7).
	"46.7": {
		Step: "46.7", Story: M4Story, Stage: "DH-S-46",
		IDs:          []string{"DH-E-ELECTRONBUILDER-2"},
		Lanes:        []Lane{Windows},
		Environment:  "clean Windows VM, standard user, published signed releases",
		NonElevated:  true,
		StandardUser: true,
		CleanMachine: true,
	},
	// harness:DSH-M5 Stage 5.10: a plugin attached by the agent on the signed-in
	// Claude Code route (D-M5-3: no vendor key) and an account linked at a hosted
	// OAuth MCP service. WSL only: an attached plugin starts confined or not at
	// all, and Windows cannot confine one that asks for no network.
	"52.14": {
		Step: "52.14", Story: closure.M5Story, Stage: "DH-S-52",
		IDs:         []string{"DH-E-BOOT-5", "DH-E-EXT-3", "DH-E-CONNECT-3", "DH-E-UISET-5"},
		Lanes:       []Lane{WSL},
		Environment: "scratch homes and plugin dirs, pinned Chrome and the signed-in Claude Code route",
		SecretScan:  true,
		Provided: map[string]ProvidedService{
			"hosted-oauth-mcp": {Input: HostedMCPInput, IDs: []string{"DH-E-CONNECT-3", "DH-E-UISET-5"}, Account: "hosted test account", Probe: probeDiscovery},
		},
		Listings: map[string][]string{
			"DH-E-BOOT-5":    {ListPluginsBefore, ListPluginsAfter, ListCopiesAfter, ListVersions},
			"DH-E-EXT-3":     {ListPluginsBefore, ListPluginsAfter, ListCopiesAfter, ListVersions},
			"DH-E-CONNECT-3": {ListLinked, ListUnlinked, ListVersions},
			"DH-E-UISET-5":   {ListLinked, ListUnlinked, ListVersions},
		},
	},
	// harness:DSH-M5 Stage 3.8: real upstream sessions imported into a scratch home,
	// a vendor upload seen by a capturing proxy, and a second device following a
	// session across an update. Step 50.9's updater scenario is batch 50.9u.
	"50.9": {
		Step: "50.9", Story: closure.M5Story, Stage: "DH-S-50",
		IDs:              []string{"DH-E-STORE-3", "DH-E-STORE-4", "DH-E-VIEW-4", "DH-E-WEBAPP-3"},
		Lanes:            []Lane{WSL},
		Environment:      "scratch homes, capturing proxy and second device",
		SecretScan:       true,
		CredentialPolicy: []string{"DH-E-STORE-4"},
		Provided: map[string]ProvidedService{
			"upstream-sessions":      {Input: UpstreamSessionsInput, IDs: []string{"DH-E-STORE-3"}},
			"vendor-upload-endpoint": {Input: VendorUploadInput, IDs: []string{"DH-E-VIEW-4"}, Account: "opted-in vendor test account"},
			"tls-proxy":              {Input: TLSProxyInput, IDs: []string{"DH-E-VIEW-4"}},
			"second-machine-browser": {Input: SecondBrowserInput, IDs: []string{"DH-E-WEBAPP-3"}},
			"published-release":      {Input: UpdateFeedInput, IDs: []string{"DH-E-WEBAPP-3"}},
		},
		Listings: map[string][]string{
			"DH-E-STORE-3":  {ListHomeBefore, ListHomeAfter, ListVersions},
			"DH-E-VIEW-4":   {ListUploadsBefore, ListUploadsAfter, ListVersions},
			"DH-E-WEBAPP-3": {ListBinaryBefore, ListBinaryAfter, ListVersions},
		},
	},
	// The updater third of step 50.9, on both lanes: WSL on the lane machine, Windows
	// in the hosted updater2-windows job, which signs its candidates (P-32 (i)).
	"50.9u": {
		Key: "50.9u", Step: "50.9", Story: closure.M5Story, Stage: "DH-S-50",
		IDs:         []string{"DH-E-ELECTRONUPDATER-2"},
		Lanes:       []Lane{WSL, Windows},
		Environment: "scratch home and private test-key feed of N and N+1",
		MacOS:       true,
		SecretScan:  true,
		Provided: map[string]ProvidedService{
			"published-release": {Input: UpdateFeedInput, IDs: []string{"DH-E-ELECTRONUPDATER-2"}},
		},
		Listings: map[string][]string{
			"DH-E-ELECTRONUPDATER-2": {ListBinaryBefore, ListBinaryAfter, ListVersions},
		},
	},
}

// InstallDir is the per-user folder the operator guide's install puts dsh.exe
// in on Windows, under %LOCALAPPDATA% (DH-E-ELECTRONBUILDER-2).
func InstallDir(localAppData string) string {
	return filepath.Join(localAppData, "Programs", "dsh")
}

// CleanMachine fails naming each dsh already on the PATH list path, or an
// existing InstallDir; an unset LOCALAPPDATA fails too.
func CleanMachine(path, localAppData string, exists func(string) bool) error {
	var found []string
	for _, dir := range filepath.SplitList(path) {
		for _, name := range []string{"dsh.exe", "dsh"} {
			if p := filepath.Join(dir, name); dir != "" && exists(p) {
				found = append(found, p)
			}
		}
	}
	switch {
	case localAppData == "":
		found = append(found, "LOCALAPPDATA is unset")
	case exists(InstallDir(localAppData)):
		found = append(found, InstallDir(localAppData)+" exists")
	}
	if len(found) > 0 {
		return fmt.Errorf("not a clean machine: %s", strings.Join(found, "; "))
	}
	return nil
}

// administratorsSID is BUILTIN\Administrators.
const administratorsSID = "S-1-5-32-544"

// Administrator reports whether "whoami /groups" output lists BUILTIN\Administrators,
// enabled or deny-only: a standard user's token does not.
func Administrator(whoamiGroups string) bool {
	for _, l := range strings.Split(whoamiGroups, "\n") {
		if slices.Contains(strings.Fields(l), administratorsSID) {
			return true
		}
	}
	return false
}

// Known lists the batch names, sorted, for usage text.
func Known() string {
	var known []string
	for k := range Batches {
		known = append(known, k)
	}
	slices.Sort(known)
	return strings.Join(known, ", ")
}

// SSHAlias checks the SSHHostInput value: one ssh alias, not empty, not starting
// with "-" (it would read as an option) and with no space or control character.
func (b Batch) SSHAlias(value string) (string, error) {
	switch {
	case value == "":
		return "", fmt.Errorf("%s is unset; batch %s needs the scratch account's ssh alias", b.SSHHostInput, b.Name())
	case strings.HasPrefix(value, "-"):
		return "", fmt.Errorf("%s=%q starts with \"-\"; it must be an ssh alias", b.SSHHostInput, value)
	case strings.ContainsFunc(value, func(r rune) bool { return r <= ' ' || r == 0x7f }):
		return "", fmt.Errorf("%s=%q holds a space or control character; it must be one ssh alias", b.SSHHostInput, value)
	}
	return value, nil
}

// ParseBatch reads a --batch value.
func ParseBatch(s string) (Batch, error) {
	b, ok := Batches[strings.TrimSpace(s)]
	if !ok {
		return Batch{}, fmt.Errorf("batch %q is not one of %s", s, Known())
	}
	return b, nil
}

// RunsOn reports whether lane runs the batch.
func (b Batch) RunsOn(lane Lane) bool { return slices.Contains(b.Lanes, lane) }

// Select returns the batch's IDs, failing naming each one that stage's indexed
// IDs (acceptance.Index.Required) do not list: a batch never runs a scenario
// its stage does not own, except a Borrowed one, which Lend checks.
func (b Batch) Select(indexed []string) ([]string, error) {
	var missing []string
	for _, id := range b.IDs {
		if _, borrowed := b.Borrowed[id]; !borrowed && !slices.Contains(indexed, id) {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("batch %s runs %s, which %s does not index", b.Name(), strings.Join(missing, ", "), b.Stage)
	}
	for id, lane := range b.OnlyOn {
		if !slices.Contains(b.IDs, id) || !b.RunsOn(lane) {
			return nil, fmt.Errorf("batch %s runs %s on the %s lane alone, but its scenarios are %v on lanes %v", b.Name(), id, lane, b.IDs, b.Lanes)
		}
	}
	return slices.Clone(b.IDs), nil
}

// On is run, the batch's selected IDs, less those OnlyOn gives another lane:
// what lane starts and requires.
func (b Batch) On(lane Lane, run []string) []string {
	return slices.DeleteFunc(slices.Clone(run), func(id string) bool {
		only, ok := b.OnlyOn[id]
		return ok && only != lane
	})
}

// Lend checks each Borrowed ID: the batch runs it, and stageIDs (a stage's
// indexed IDs, acceptance.Index.Required) lists it under the stage it names.
func (b Batch) Lend(stageIDs func(stage string) ([]string, error)) error {
	ids := make([]string, 0, len(b.Borrowed))
	for id := range b.Borrowed {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var errs []string
	for _, id := range ids {
		owner := b.Borrowed[id]
		if !slices.Contains(b.IDs, id) {
			errs = append(errs, fmt.Sprintf("borrows %s, which it does not run", id))
			continue
		}
		indexed, err := stageIDs(owner)
		if err != nil {
			errs = append(errs, err.Error())
		} else if !slices.Contains(indexed, id) {
			errs = append(errs, fmt.Sprintf("borrows %s from %s, which does not index it", id, owner))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("batch %s %s", b.Name(), strings.Join(errs, "; "))
	}
	return nil
}

// ACLRoots splits the ACLInput value into its directories exactly as the
// scenario does (raw filepath.SplitList, no trimming), failing when it names
// other than ACLDirs entries, an empty or space-padded entry, or a directory
// twice, so a value the preflight passes is one the scenario accepts.
func (b Batch) ACLRoots(value string) ([]string, error) {
	dirs := filepath.SplitList(value)
	if len(dirs) != b.ACLDirs {
		return nil, fmt.Errorf("%s names %d directories; batch %s needs exactly the scratch account's %d user directories", b.ACLInput, len(dirs), b.Name(), b.ACLDirs)
	}
	for i, d := range dirs {
		if d == "" || strings.TrimSpace(d) != d {
			return nil, fmt.Errorf("%s entry %d (%q) is empty or space-padded", b.ACLInput, i+1, d)
		}
		for _, prev := range dirs[:i] {
			if samePath(prev, d) {
				return nil, fmt.Errorf("%s names %s twice", b.ACLInput, d)
			}
		}
	}
	return dirs, nil
}

// samePath compares two directories after filepath.Clean, ignoring case on
// Windows, whose file systems compare names case-insensitively.
func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// elevatedLabels are the mandatory-label SIDs of an elevated token: high and
// system integrity. A filtered (non-elevated) administrator and a standard user
// carry medium (S-1-16-8192).
var elevatedLabels = []string{"S-1-16-12288", "S-1-16-16384"}

// Elevated reports whether "whoami /groups" output names an elevated token's
// mandatory label, and which. The SIDs are matched, not the localized names.
func Elevated(whoamiGroups string) (string, bool) {
	for _, l := range strings.Split(whoamiGroups, "\n") {
		for _, sid := range elevatedLabels {
			if slices.Contains(strings.Fields(l), sid) {
				return sid, true
			}
		}
	}
	return "", false
}

// ACLDiff returns, for each directory (or other listed key, such as the ssh
// scratch account's home) whose listing after differs from before, a
// line naming it and the entries added and removed; none when every listing is
// unchanged. A directory missing from after counts as changed.
func ACLDiff(before, after map[string]string) []string {
	var dirs []string
	for d := range before {
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)
	var out []string
	for _, d := range dirs {
		a, ok := after[d]
		if !ok {
			out = append(out, fmt.Sprintf("%s: no listing after the run", d))
			continue
		}
		b := aclLines(before[d])
		al := aclLines(a)
		var added, removed []string
		for _, l := range al {
			if !slices.Contains(b, l) {
				added = append(added, l)
			}
		}
		for _, l := range b {
			if !slices.Contains(al, l) {
				removed = append(removed, l)
			}
		}
		if len(added) > 0 || len(removed) > 0 {
			out = append(out, fmt.Sprintf("%s: added %q, removed %q", d, added, removed))
		}
	}
	return out
}

// aclLines are a listing's non-blank lines, trimmed: icacls pads continuation
// lines to the width of the path.
func aclLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

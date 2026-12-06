package main

// The S47 publication set (C160; impl.md DH-S-47; implementation-plan Stages 9.3
// to 9.5): every carried row of the merged ledger whose stage is DH-S-47, from
// whichever fragment it came, plus the D-7 rows added by id (M4-C-24). Every
// known-limits page, the exit table and the link check read this one set; none
// reads trace/fragments/K1.jsonl alone, which would miss UP-DEBT-found.Q3.1.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const s47Stage = "DH-S-47"

// limitArea is one step of DH-S-47: the area specification whose carried rows it
// publishes, and the page under docs/harness/limits that holds them. Generated
// pages are written by `harness-trace limits` from the set; the Stage 9.3 pages
// (47.1..47.8) are written by hand, because they carry the decision records and
// product surfaces of each row, which the ledger does not hold, and the command
// never overwrites them (Stage 9.5 generates every page). TestLimitPagesMatchTheSet
// holds both kinds to the set.
type limitArea struct {
	Step, Title, Spec, Page string
	Generated               bool
}

// limitAreas are the steps 47.1..47.15 in impl.md order, then the D-7 group.
var limitAreas = []limitArea{
	{"47.1", "Tools", "areas/tools.md", "tools.md", false},
	{"47.2", "Model providers", "areas/llm.md", "llm.md", false},
	{"47.3", "Session store", "areas/session-store.md", "session-store.md", false},
	{"47.4", "Session views", "areas/session-views.md", "session-views.md", false},
	{"47.5", "Filesystem", "areas/filesystem.md", "filesystem.md", false},
	{"47.6", "Execution", "areas/execution.md", "execution.md", false},
	{"47.7", "Sandbox and SSH", "areas/sandbox-ssh.md", "sandbox-ssh.md", false},
	{"47.8", "Script calling and workflows", "areas/ptc-workflow.md", "ptc-workflow.md", false},
	{"47.9", "Subagents and teams", "areas/subagent-team.md", "subagent-team.md", true},
	{"47.10", "Jobs, schedules, goals and plan mode", "areas/jobs-schedule-goal-plan.md", "jobs-schedule-goal-plan.md", true},
	{"47.11", "Context, compaction and skills", "areas/context-compaction-skill.md", "context-compaction-skill.md", true},
	{"47.12", "MCP, language servers, web and connectors", "areas/mcp-lsp-web-connector.md", "mcp-lsp-web-connector.md", true},
	{"47.13", "Documents", "areas/document-browser-computer.md", "document-browser-computer.md", true},
	{"47.14", "Interactions and credentials", "areas/interaction-credentials.md", "interaction-credentials.md", true},
	{"47.15", "Host and telemetry", "areas/host-telemetry.md", "host-telemetry.md", true},
	{d7Step, "Vendor contract gaps (D-7)", "", "vendor-contract-gaps.md", true},
}

const d7Step = "D-7"

// d7Units are the two vendor contract gaps of decision D-7 (M4-C-24). The ledger
// keeps them at stage DH-S-35, class unresolved; they join the set by id only.
var d7Units = []string{
	"UP-DEBT-limit.packages.llm.llm-deepseek-account.4",
	"UP-DEBT-marker.packages/account/deepseek-account/src/protocol.ts:245",
}

// d7Seen is what the product shows for each D-7 gap; the surface tests assert it.
var d7Seen = map[string]string{
	d7Units[0]: "The model picker offers no reasoning-effort selector for the vendor's own route.",
	d7Units[1]: "The turn ends with the generic provider error `llm/server`, whose message carries the code, for example `unknown vendor error \"40001\"`.",
}

// plannedFeature marks rows that describe a deliverable the area specification places at
// P2 and this release does not ship, so a page never presents its limit as observed
// behaviour. Unit is an id prefix when it ends in "." and an exact id otherwise. Dir is the
// package that will hold the deliverable and Design its anchor in the row's area
// specification. TestPlannedFeaturesAreNotShipped fails once Dir exists or the deliverable
// is no longer P2, so the mark goes when the feature lands.
type plannedFeature struct{ Unit, Dir, Design string }

var limitPlanned = []plannedFeature{
	{"UP-DEBT-limit.packages.subagent.subagent-acp.", "src/harness/internal/delegate/subagent/acp", "dh-d-subagent-7"},
	{"UP-DEBT-limit.packages.subagent.subagent-dsh-sdk.", "src/harness/internal/delegate/subagent/sdkchild", "dh-d-subagent-7"},
	{"UP-DEBT-limit.packages.subagent.subagent-claude-code.", "src/harness/internal/delegate/subagent/claudecode", "dh-d-subagent-8"},
	{"UP-DEBT-limit.packages.subagent.subagent-codex.", "src/harness/internal/delegate/subagent/codex", "dh-d-subagent-8"},
	{"UP-DEBT-limit.packages.subagent.subagent.3", "src/harness/internal/delegate/subagent/external", "dh-d-subagent-7"},
	{"UP-DEBT-limit.packages.connector.", "src/harness/internal/connect/connector", "dh-d-connect-9"},
	{"UP-DEBT-limit.packages.lsp.", "src/harness/internal/connect/lsp", "dh-d-connect-5"},
	{"UP-DEBT-limit.packages.web.web-search-deepseek.", "src/harness/internal/connect/web/deepseeksearch", "dh-d-connect-11"},
	{"UP-DEBT-limit.packages.browser-use.", "src/harness/internal/media/browser", "dh-d-media-5"},
	{"UP-DEBT-limit.packages.computer-use.", "src/harness/internal/media/computer", "dh-d-media-6"},
	{"UP-DEBT-limit.packages.host.open-in-app.", "src/harness/internal/host/openpath", "dh-d-host-9"},
	{"UP-DEBT-limit.packages.host.product-telemetry-otel.", "src/harness/internal/host/telemetry/report", "dh-d-host-6"},
}

// planned returns the P2 feature a row describes, if any.
func planned(id string) (plannedFeature, bool) {
	for _, p := range limitPlanned {
		if p.Unit == id || (strings.HasSuffix(p.Unit, ".") && strings.HasPrefix(id, p.Unit)) {
			return p, true
		}
	}
	return plannedFeature{}, false
}

// setWant is what the committed ledger must yield. The per-area counts are the
// ledger's, not impl.md's first-review counts (views 5 not 4, execution 20 not
// 21, sandbox 14 not 12, mcp 19 not 17, interactions 15 not 16, host 2 not 3).
// DH-ADR-41 resolved UP-DEBT-limit.packages.account.deepseek-account.1, so the
// stage holds 177 rows, 44 of them platform limits.
type setWant struct {
	Stage, PlatformLimits, ScopeBoundaries int
	Areas                                  map[string]int
}

var s47Want = setWant{Stage: 177, PlatformLimits: 44, ScopeBoundaries: 133, Areas: map[string]int{
	"47.1": 6, "47.2": 3, "47.3": 5, "47.4": 5, "47.5": 8, "47.6": 20, "47.7": 14, "47.8": 8,
	"47.9": 26, "47.10": 13, "47.11": 30, "47.12": 19, "47.13": 3, "47.14": 15, "47.15": 2, d7Step: len(d7Units),
}}

// The platform column (M4-C-21): the platform a row is observed on.
const (
	platAny          = "any"
	platLinux        = "linux"
	platWindows      = "windows"
	platMacOS        = "macos"
	platLinuxWindows = "linux+windows"
	platMacOSWindows = "macos+windows"
)

// registerPlatforms maps the "Platform or third party" column of the core
// register's section 6 to the platform a row is observed on. A limit of the Go
// runtime, of a protocol or of a third party holds everywhere: any; PowerShell
// is such a third party, since pwsh runs on every platform. The column is where
// the limit is observed (DH-S-47, "Platform decisions"): tmux is windows, the
// only platform where the contributor does nothing; a limit inherited by
// scripts and remote commands is linux+windows, one observation per sandbox
// backend.
var registerPlatforms = map[string]string{
	"Go runtime":               platAny,
	"Windows consoles":         platWindows,
	"Windows restricted token": platWindows,
	"Windows named pipes":      platWindows,
	"Windows access lists":     platWindows,
	"macOS":                    platMacOS,
	"Linux kernel":             platLinux,
	"macOS and Windows":        platMacOSWindows,
	"Shells":                   platAny,
	"Inherited by scripts and remote commands": platLinuxWindows,
	"Remote execution":                         platAny,
	"Operating-system processes":               platAny,
	"PowerShell":                               platAny,
	"Client and server":                        platAny,
	"Acting on the outside world":              platAny,
	"HTTP":                                     platAny,
	"Browser clipboard":                        platAny,
	"Text encodings":                           platAny,
	"Model providers":                          platAny,
	"LibreOffice":                              platAny,
	"tmux":                                     platWindows,
	"Linear":                                   platAny,
	"Language servers":                         platAny,
	"Go MCP SDK":                               platAny,
	"Vendor model-backed search":               platAny,
	"Vendor account service":                   platAny,
}

// LimitRow is one row of the publication set.
type LimitRow struct {
	Unit     string
	Step     string
	Class    string // platform-limit, scope-boundary, or unresolved for a D-7 row
	Platform string
	Stage    string // the ledger stage, unchanged: DH-S-35 for a D-7 row
	Spec     string // the ledger spec, which a page row links
	Fragment string // the agent whose row won the merge
	Reason   string
	Links    []string
}

// PublicationSet is the S47 publication set, in step order, then by unit id.
type PublicationSet struct{ Rows []LimitRow }

var reRegisterUnit = regexp.MustCompile("`L:([^`]+)`")

// parseRegisterPlatforms reads section 6 of the core register and returns the
// platform of each unit it names. A platform text with no mapping is a problem,
// so a new register row cannot be published without a platform.
func parseRegisterPlatforms(md string) (map[string]string, []string) {
	out := map[string]string{}
	var problems []string
	body := mdSection(md, "## 6. Platform limits")
	if body == "" {
		return out, []string{"the register has no section \"## 6. Platform limits\""}
	}
	for _, line := range strings.Split(body, "\n") {
		cells := tableCells(line)
		if len(cells) < 3 || !strings.HasPrefix(cells[0], "**") {
			continue
		}
		name := strings.Trim(cells[0], "* ")
		plat, ok := registerPlatforms[name]
		if !ok {
			problems = append(problems, fmt.Sprintf("register section 6: no platform for %q", name))
			continue
		}
		for _, m := range reRegisterUnit.FindAllStringSubmatch(cells[2], -1) {
			out["UP-DEBT-limit.packages."+m[1]] = plat
		}
	}
	return out, problems
}

// buildPublicationSet takes the merged ledger's rows and the register's
// platforms. Every carried DH-S-47 row is a member, whatever its fragment; the
// D-7 units are added by id and must not already be DH-S-47 rows.
func buildPublicationSet(ledger []Row, platforms map[string]string) (PublicationSet, []string) {
	var problems []string
	step := map[string]string{}
	for _, a := range limitAreas {
		if a.Spec != "" {
			step[a.Spec] = a.Step
		}
	}
	byUnit := map[string]Row{}
	for _, r := range ledger {
		if r.Unit == "" {
			continue
		}
		if _, dup := byUnit[r.Unit]; dup {
			problems = append(problems, fmt.Sprintf("unit %s has two ledger rows", r.Unit))
		}
		byUnit[r.Unit] = r
	}
	var set PublicationSet
	for _, id := range sortedKeys(byUnit) {
		r := byUnit[id]
		if r.Stage != s47Stage {
			continue
		}
		lr := LimitRow{Unit: id, Step: step[strings.SplitN(r.Spec, "#", 2)[0]], Class: r.Class, Stage: r.Stage, Spec: r.Spec,
			Fragment: r.Agent, Reason: r.Reason, Links: r.Links}
		switch {
		case r.Disposition != "carried":
			problems = append(problems, fmt.Sprintf("%s names %s but is %s, not carried", id, s47Stage, r.Disposition))
		case lr.Step == "":
			problems = append(problems, fmt.Sprintf("%s: spec %s is not an area of %s", id, r.Spec, s47Stage))
		}
		switch r.Class {
		case "scope-boundary":
			lr.Platform = platAny
		case "platform-limit":
			if lr.Platform = platforms[id]; lr.Platform == "" {
				problems = append(problems, fmt.Sprintf("%s is a platform limit missing from register section 6", id))
			}
		default:
			problems = append(problems, fmt.Sprintf("%s: class %q is neither platform-limit nor scope-boundary", id, r.Class))
		}
		set.Rows = append(set.Rows, lr)
	}
	listed := map[string]bool{}
	for _, id := range d7Units {
		r, ok := byUnit[id]
		switch {
		case listed[id]:
			problems = append(problems, fmt.Sprintf("D-7 unit %s is listed twice", id))
			continue
		case !ok:
			problems = append(problems, fmt.Sprintf("D-7 unit %s is not in the ledger", id))
			continue
		case r.Stage == s47Stage:
			problems = append(problems, fmt.Sprintf("D-7 unit %s is already a %s row", id, s47Stage))
			continue
		}
		listed[id] = true
		set.Rows = append(set.Rows, LimitRow{Unit: id, Step: d7Step, Class: r.Class, Platform: platAny, Stage: r.Stage,
			Spec: r.Spec, Fragment: r.Agent, Reason: r.Reason, Links: r.Links})
	}
	order := map[string]int{}
	for i, a := range limitAreas {
		order[a.Step] = i
	}
	sort.SliceStable(set.Rows, func(i, j int) bool {
		a, b := set.Rows[i], set.Rows[j]
		if order[a.Step] != order[b.Step] {
			return order[a.Step] < order[b.Step]
		}
		return a.Unit < b.Unit
	})
	return set, problems
}

// counts is the number of DH-S-47 rows, of each class among them, and of every
// step, D-7 included.
func (s PublicationSet) counts() (stage, platform, scope int, steps map[string]int) {
	steps = map[string]int{}
	for _, r := range s.Rows {
		steps[r.Step]++
		if r.Step == d7Step {
			continue
		}
		stage++
		switch r.Class {
		case "platform-limit":
			platform++
		case "scope-boundary":
			scope++
		}
	}
	return
}

// check compares the set with w and names every difference, with how many rows
// are missing or extra.
func (s PublicationSet) check(w setWant) []string {
	var problems []string
	diff := func(what string, got, want int) {
		switch {
		case got < want:
			problems = append(problems, fmt.Sprintf("%s: %d rows, want %d (%d short)", what, got, want, want-got))
		case got > want:
			problems = append(problems, fmt.Sprintf("%s: %d rows, want %d (%d extra)", what, got, want, got-want))
		}
	}
	stage, platform, scope, steps := s.counts()
	diff(s47Stage, stage, w.Stage)
	diff("platform limits", platform, w.PlatformLimits)
	diff("scope boundaries", scope, w.ScopeBoundaries)
	for _, a := range limitAreas {
		if want, ok := w.Areas[a.Step]; ok {
			diff(a.Step+" "+a.Title, steps[a.Step], want)
		}
	}
	return problems
}

func (s PublicationSet) row(unit string) (LimitRow, bool) {
	for _, r := range s.Rows {
		if r.Unit == unit {
			return r, true
		}
	}
	return LimitRow{}, false
}

// listing is the set as one line per row: step, unit, class, platform and
// ledger stage. It is the golden of the set and the stdout of `limits`.
func (s PublicationSet) listing() string {
	var b strings.Builder
	for _, r := range s.Rows {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\n", r.Step, r.Unit, r.Class, r.Platform, r.Stage)
	}
	return b.String()
}

// summary is the counts of the set, which `limits` writes to stderr.
func (s PublicationSet) summary() string {
	var b strings.Builder
	stage, platform, scope, steps := s.counts()
	fmt.Fprintf(&b, "%s: %d rows (%d platform limits, %d scope boundaries) + %d D-7 rows\n",
		s47Stage, stage, platform, scope, steps[d7Step])
	for _, a := range limitAreas {
		fmt.Fprintf(&b, "%s %s: %d\n", a.Step, a.Title, steps[a.Step])
	}
	fmt.Fprintf(&b, "publication set: %d ids\n", len(s.Rows))
	return b.String()
}

const generatedMark = "<!-- Generated by `harness-trace limits` from trace/ledger.jsonl and section 6 of debt/carried-core.md. Edit those, not this page. -->\n"

var classNames = map[string]string{"platform-limit": "platform limit", "scope-boundary": "scope boundary", "unresolved": "unresolved"}

// renderLimitPage is the generated page of one area, with one anchor per unit.
func renderLimitPage(a limitArea, s PublicationSet) string {
	var rows []LimitRow
	count := map[string]int{}
	nPlanned := 0
	for _, r := range s.Rows {
		if r.Step == a.Step {
			rows = append(rows, r)
			count[r.Class]++
			if _, ok := planned(r.Unit); ok {
				nPlanned++
			}
		}
	}
	var b strings.Builder
	b.WriteString(generatedMark)
	if a.Step == d7Step {
		fmt.Fprintf(&b, "# %s\n\n", a.Title)
		fmt.Fprintf(&b, "These %d rows are gaps in the vendor's published contract (tech-spec D-7, M4-C-24). The ledger keeps them unresolved at DH-S-35; this page states what `dsh` does until the vendor publishes the missing fact.\n\n", len(rows))
	} else {
		fmt.Fprintf(&b, "# %s %s: known limits\n\n", a.Step, a.Title)
		fmt.Fprintf(&b, "These %d rows are the known limits of `dsh` in this area (%s). Platform limits: %d. Scope boundaries: %d. A platform limit is a fact of the named platform or third party; a scope boundary is a choice the specification states.\n\n",
			len(rows), s47Stage, count["platform-limit"], count["scope-boundary"])
	}
	if nPlanned > 0 {
		fmt.Fprintf(&b, "%d of these rows describe a feature the area specification places at P2. Such a feature is not in this release: the row is marked **Planned (P2), not in this release**, links the deliverable that will ship it, and states the limit the feature will have then, not behaviour of the shipped product.\n\n", nPlanned)
	}
	b.WriteString("| Unit | Class | Platform | The limit | Record |\n|---|---|---|---|---|\n")
	for _, r := range rows {
		spec := strings.SplitN(r.Spec, "#", 2)[0]
		name := strings.TrimSuffix(filepath.Base(spec), ".md")
		text := r.Reason
		if seen := d7Seen[r.Unit]; seen != "" && a.Step == d7Step {
			text += " " + seen
		}
		text = cell(text)
		if p, ok := planned(r.Unit); ok {
			text = fmt.Sprintf("**Planned (P2), not in this release** ([%s](../%s#%s)). %s", strings.ToUpper(p.Design), spec, p.Design, text)
		}
		fmt.Fprintf(&b, "| <a id=\"%s\"></a>`%s` | %s | %s | %s | [%s](../%s) |\n", r.Unit, r.Unit, classNames[r.Class], r.Platform, text, name, spec)
	}
	return b.String()
}

// loadPublicationSet builds the set from the committed merged ledger and the
// core register.
func loadPublicationSet(c config) (PublicationSet, []string, error) {
	rows, bad, err := readJSONL[Row](filepath.Join(c.trace, "ledger.jsonl"))
	if err != nil {
		return PublicationSet{}, nil, err
	}
	if len(bad) > 0 {
		return PublicationSet{}, nil, fmt.Errorf("ledger is corrupt: %s", bad[0])
	}
	reg, err := os.ReadFile(filepath.Join(c.docs, "debt", "carried-core.md"))
	if err != nil {
		return PublicationSet{}, nil, err
	}
	plats, problems := parseRegisterPlatforms(string(reg))
	set, more := buildPublicationSet(rows, plats)
	return set, append(problems, more...), nil
}

// pageAreas is the generated areas that groups names, every generated area when
// groups is empty. An unknown group, or a hand-written one, is an error.
func pageAreas(groups string) ([]limitArea, error) {
	byStep := map[string]limitArea{}
	for _, a := range limitAreas {
		byStep[a.Step] = a
	}
	want := map[string]bool{}
	for _, g := range strings.Split(groups, ",") {
		if g = strings.TrimSpace(g); g == "" {
			continue
		}
		a, ok := byStep[g]
		switch {
		case !ok:
			return nil, fmt.Errorf("unknown group %q (want 47.9..47.15 or D-7)", g)
		case !a.Generated:
			return nil, fmt.Errorf("group %s: docs/harness/limits/%s is written by hand (Stage 9.3), not generated", g, a.Page)
		}
		want[g] = true
	}
	var out []limitArea
	for _, a := range limitAreas {
		if a.Generated && (len(want) == 0 || want[a.Step]) {
			out = append(out, a)
		}
	}
	return out, nil
}

// runLimits prints the publication set to stdout and its counts and problems to
// stderr, and writes the generated pages of the named groups (all when empty)
// unless the set itself is broken. With an evidence record it runs the closure
// check over its exit table, for the listed steps.
func runLimits(c config, groups, evidence, steps string) (bool, error) {
	pages, err := pageAreas(groups)
	if err != nil {
		return false, err
	}
	set, problems, err := loadPublicationSet(c)
	if err != nil {
		return false, err
	}
	if len(problems) == 0 {
		dir := filepath.Join(c.docs, "limits")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return false, err
		}
		for _, a := range pages {
			if err := os.WriteFile(filepath.Join(dir, a.Page), []byte(renderLimitPage(a, set)), 0o644); err != nil {
				return false, err
			}
		}
	}
	problems = append(problems, set.check(s47Want)...)
	fmt.Print(set.listing())
	fmt.Fprint(os.Stderr, set.summary())
	if evidence != "" {
		md, err := os.ReadFile(evidence)
		if err != nil {
			return false, err
		}
		sel, bad := set.only(steps)
		problems = append(problems, bad...)
		problems = append(problems, checkExitTable(string(md), sel)...)
	}
	if len(problems) > 0 {
		fmt.Fprintf(os.Stderr, "%d problems:\n", len(problems))
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, "  -", p)
		}
		return false, nil
	}
	fmt.Fprintln(os.Stderr, "ok")
	return true, nil
}

// only is the subset of s whose step is listed, all of s for an empty list, and
// one problem per listed step that is not a step of limitAreas and one for a
// selection that holds no row, so a closure check never passes on nothing.
func (s PublicationSet) only(steps string) (PublicationSet, []string) {
	if strings.TrimSpace(steps) == "" {
		if len(s.Rows) == 0 {
			return s, []string{"the publication set is empty: nothing to check"}
		}
		return s, nil
	}
	known := map[string]bool{}
	for _, a := range limitAreas {
		known[a.Step] = true
	}
	keep := map[string]bool{}
	var problems []string
	for _, st := range strings.Split(steps, ",") {
		st = strings.TrimSpace(st)
		if !known[st] {
			problems = append(problems, fmt.Sprintf("-steps: %q is not a step of the publication set", st))
			continue
		}
		keep[st] = true
	}
	var out PublicationSet
	for _, r := range s.Rows {
		if keep[r.Step] {
			out.Rows = append(out.Rows, r)
		}
	}
	if len(out.Rows) == 0 {
		problems = append(problems, fmt.Sprintf("-steps %s selects no row: nothing to check", steps))
	}
	return out, problems
}

// mdSection is the body of the section that starts with heading, up to the next
// heading of the same or a higher level.
func mdSection(md, heading string) string {
	level := strings.IndexByte(heading, ' ')
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) != heading {
			continue
		}
		var body []string
		for _, m := range lines[i+1:] {
			if n := strings.IndexByte(m, ' '); n > 0 && n <= level && strings.Trim(m[:n], "#") == "" {
				break
			}
			body = append(body, m)
		}
		return strings.Join(body, "\n")
	}
	return ""
}

// tableCells splits one Markdown table line into trimmed cells; nil when the
// line is not a table row or is its separator.
func tableCells(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "|---") || strings.HasPrefix(line, "| ---") {
		return nil
	}
	parts := strings.Split(strings.Trim(line, "|"), "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

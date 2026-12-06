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
// publishes, and the page under docs/harness/limits that holds them.
type limitArea struct {
	Step, Title, Spec, Page string
}

// limitAreas are the steps 47.1..47.15 in impl.md order, then the D-7 group.
var limitAreas = []limitArea{
	{"47.1", "Tools", "areas/tools.md", "tools.md"},
	{"47.2", "Model providers", "areas/llm.md", "llm.md"},
	{"47.3", "Session store", "areas/session-store.md", "session-store.md"},
	{"47.4", "Session views", "areas/session-views.md", "session-views.md"},
	{"47.5", "Filesystem", "areas/filesystem.md", "filesystem.md"},
	{"47.6", "Execution", "areas/execution.md", "execution.md"},
	{"47.7", "Sandbox and SSH", "areas/sandbox-ssh.md", "sandbox-ssh.md"},
	{"47.8", "Script calling and workflows", "areas/ptc-workflow.md", "ptc-workflow.md"},
	{"47.9", "Subagents and teams", "areas/subagent-team.md", "subagent-team.md"},
	{"47.10", "Jobs, schedules, goals and plan mode", "areas/jobs-schedule-goal-plan.md", "jobs-schedule-goal-plan.md"},
	{"47.11", "Context, compaction and skills", "areas/context-compaction-skill.md", "context-compaction-skill.md"},
	{"47.12", "MCP, language servers, web and connectors", "areas/mcp-lsp-web-connector.md", "mcp-lsp-web-connector.md"},
	{"47.13", "Documents, browser use and computer use", "areas/document-browser-computer.md", "document-browser-computer.md"},
	{"47.14", "Interactions and credentials", "areas/interaction-credentials.md", "interaction-credentials.md"},
	{"47.15", "Host and telemetry", "areas/host-telemetry.md", "host-telemetry.md"},
	{d7Step, "Vendor contract gaps (D-7)", "", "vendor-contract-gaps.md"},
}

const d7Step = "D-7"

// d7Units are the two vendor contract gaps of decision D-7 (M4-C-24). The ledger
// keeps them at stage DH-S-35, class unresolved; they join the set by id only.
var d7Units = []string{
	"UP-DEBT-limit.packages.llm.llm-deepseek-account.4",
	"UP-DEBT-marker.packages/account/deepseek-account/src/protocol.ts:245",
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
// runtime, of a protocol or of a third party holds everywhere: any.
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
	"PowerShell":                               platWindows,
	"Client and server":                        platAny,
	"Acting on the outside world":              platAny,
	"HTTP":                                     platAny,
	"Browser clipboard":                        platAny,
	"Text encodings":                           platAny,
	"Model providers":                          platAny,
	"LibreOffice":                              platAny,
	"tmux":                                     platLinuxWindows,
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
		lr := LimitRow{Unit: id, Step: step[r.Spec], Class: r.Class, Fragment: r.Agent, Reason: r.Reason, Links: r.Links}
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
	for _, id := range d7Units {
		r, ok := byUnit[id]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("D-7 unit %s is not in the ledger", id))
			continue
		case r.Stage == s47Stage:
			problems = append(problems, fmt.Sprintf("D-7 unit %s is already a %s row", id, s47Stage))
			continue
		}
		set.Rows = append(set.Rows, LimitRow{Unit: id, Step: d7Step, Class: r.Class, Platform: platAny,
			Fragment: r.Agent, Reason: r.Reason, Links: r.Links})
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

// listing is the set as text: the counts, then one line per row (step,
// platform, class, fragment, unit). It is the golden of the set.
func (s PublicationSet) listing() string {
	var b strings.Builder
	stage, platform, scope, steps := s.counts()
	fmt.Fprintf(&b, "# S47 publication set: %d %s rows (%d platform limits, %d scope boundaries) + %d D-7 rows = %d\n",
		stage, s47Stage, platform, scope, steps[d7Step], len(s.Rows))
	for _, a := range limitAreas {
		fmt.Fprintf(&b, "# %s %s: %d\n", a.Step, a.Title, steps[a.Step])
	}
	for _, r := range s.Rows {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\n", r.Step, r.Platform, r.Class, r.Fragment, r.Unit)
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

// runLimits prints the publication set and its problems; with an evidence
// record it runs the closure check over its exit table, for the listed steps.
func runLimits(c config, evidence, steps string) (bool, error) {
	set, problems, err := loadPublicationSet(c)
	if err != nil {
		return false, err
	}
	problems = append(problems, set.check(s47Want)...)
	fmt.Print(set.listing())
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
		fmt.Printf("%d problems:\n", len(problems))
		printProblems(problems)
		return false, nil
	}
	fmt.Println("ok")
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

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// The S47 publication set (C160) is every merged ledger row with stage DH-S-47 plus the
// fixed D-7 inclusion list. It is built from the merged ledger, never from one fragment:
// UP-DEBT-found.Q3.1 comes from Q3.jsonl, the rest from K1.jsonl.

const limitsStage = "DH-S-47"

// limitGroup is one known-limits page: an impl.md DH-S-47 area, or the D-7 group.
type limitGroup struct {
	Num   string // 47.1 .. 47.15, or D-7
	Slug  string // page name under docs/harness/limits
	Spec  string // the area specification whose rows the group holds; empty for D-7
	Title string
}

var limitGroups = []limitGroup{
	{"47.1", "tools", "areas/tools.md", "Tools"},
	{"47.2", "llm", "areas/llm.md", "Models and providers"},
	{"47.3", "session-store", "areas/session-store.md", "Session store"},
	{"47.4", "session-views", "areas/session-views.md", "Session views"},
	{"47.5", "filesystem", "areas/filesystem.md", "Files"},
	{"47.6", "execution", "areas/execution.md", "Execution"},
	{"47.7", "sandbox-ssh", "areas/sandbox-ssh.md", "Sandbox and SSH"},
	{"47.8", "ptc-workflow", "areas/ptc-workflow.md", "Scripts and workflows"},
	{"47.9", "subagent-team", "areas/subagent-team.md", "Subagents and teams"},
	{"47.10", "jobs-schedule-goal-plan", "areas/jobs-schedule-goal-plan.md", "Jobs, schedules, goals and plan mode"},
	{"47.11", "context-compaction-skill", "areas/context-compaction-skill.md", "Context, compaction and skills"},
	{"47.12", "mcp-lsp-web-connector", "areas/mcp-lsp-web-connector.md", "MCP, language servers, web and connectors"},
	{"47.13", "document-browser-computer", "areas/document-browser-computer.md", "Documents"},
	{"47.14", "interaction-credentials", "areas/interaction-credentials.md", "Interactions and credentials"},
	{"47.15", "host-telemetry", "areas/host-telemetry.md", "Host and telemetry"},
	{d7Group, "vendor-contract-gaps", "", "Vendor contract gaps (D-7)"},
}

const d7Group = "D-7"

// d7Units are the vendor contract gaps of tech-spec D-7 (M4-C-24). The ledger keeps them
// unresolved at DH-S-35; they are published by id, never by restaging their rows.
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

// limitPlatforms maps the "Platform or third party" column of the register's section 6
// to the platform a row is verified on (M4-C-21). Third parties are "any": the limit
// holds on every platform. An unknown label fails the build so that a new register row
// gets a platform on purpose.
var limitPlatforms = map[string]string{
	"Go runtime":               "any",
	"Windows consoles":         "windows",
	"Windows restricted token": "windows",
	"Windows named pipes":      "windows",
	"Windows access lists":     "windows",
	"macOS":                    "macos",
	"Linux kernel":             "linux",
	"macOS and Windows":        "macos+windows",
	"tmux":                     "windows",
	"Shells":                   "any",
	"Inherited by scripts and remote commands": "any",
	"Remote execution":                         "any",
	"Operating-system processes":               "any",
	"PowerShell":                               "any",
	"Client and server":                        "any",
	"Acting on the outside world":              "any",
	"HTTP":                                     "any",
	"Browser clipboard":                        "any",
	"Text encodings":                           "any",
	"Model providers":                          "any",
	"LibreOffice":                              "any",
	"Linear":                                   "any",
	"Language servers":                         "any",
	"Go MCP SDK":                               "any",
	"Vendor model-backed search":               "any",
	"Vendor account service":                   "any",
}

// limitRow is one member of the publication set.
type limitRow struct {
	ID       string
	Group    limitGroup
	Class    string
	Platform string
	Stage    string // the ledger stage, unchanged: DH-S-35 for the D-7 rows
	Spec     string
	Text     string // the page description: the ledger reason
}

var (
	rePlatformRow = regexp.MustCompile(`^\| \*\*(.+?)\*\* \|`)
	reLimitUnit   = regexp.MustCompile("`L:([^`]+)`")
)

// readPlatforms reads section 6 of the carried-debt register into unit id -> platform.
func readPlatforms(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	_, sec, ok := strings.Cut(string(b), "## 6. Platform limits")
	if !ok {
		return nil, fmt.Errorf("%s: no section 6", filepath.Base(path))
	}
	sec, _, _ = strings.Cut(sec, "\n## ")
	out := map[string]string{}
	for _, line := range strings.Split(sec, "\n") {
		m := rePlatformRow.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		p, ok := limitPlatforms[m[1]]
		if !ok {
			return nil, fmt.Errorf("%s: platform %q has no mapping", filepath.Base(path), m[1])
		}
		cells := strings.Split(line, "|")
		if len(cells) < 4 {
			continue
		}
		for _, u := range reLimitUnit.FindAllStringSubmatch(cells[3], -1) {
			out["UP-DEBT-limit.packages."+u[1]] = p
		}
	}
	return out, nil
}

// buildLimits builds the publication set from merged ledger rows, in page order.
func buildLimits(rows []Row, platforms map[string]string) ([]limitRow, error) {
	bySpec := map[string]limitGroup{}
	var d7 limitGroup
	for _, g := range limitGroups {
		if g.Num == d7Group {
			d7 = g
		} else {
			bySpec[g.Spec] = g
		}
	}
	byUnit := map[string]Row{}
	for _, r := range rows {
		if r.Unit != "" {
			byUnit[r.Unit] = r
		}
	}
	var errs []error
	seen := map[string]bool{}
	members := map[string][]limitRow{}
	add := func(r Row, g limitGroup) {
		if seen[r.Unit] {
			errs = append(errs, fmt.Errorf("duplicate id %s in the publication set", r.Unit))
			return
		}
		seen[r.Unit] = true
		p := "any"
		if r.Class == "platform-limit" {
			if p = platforms[r.Unit]; p == "" {
				errs = append(errs, fmt.Errorf("%s: platform limit without a row in register section 6", r.Unit))
			}
		}
		members[g.Num] = append(members[g.Num], limitRow{ID: r.Unit, Group: g, Class: r.Class, Platform: p, Stage: r.Stage, Spec: r.Spec, Text: r.Reason})
	}
	for _, r := range rows {
		if r.Unit == "" || r.Stage != limitsStage {
			continue
		}
		g, ok := bySpec[strings.SplitN(r.Spec, "#", 2)[0]]
		if !ok {
			errs = append(errs, fmt.Errorf("%s: spec %q is not a known-limits area", r.Unit, r.Spec))
			continue
		}
		add(r, g)
	}
	for _, id := range d7Units {
		r, ok := byUnit[id]
		if !ok {
			errs = append(errs, fmt.Errorf("D-7 unit %s is not in the ledger", id))
			continue
		}
		add(r, d7)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	var out []limitRow
	for _, g := range limitGroups {
		ms := members[g.Num]
		sort.Slice(ms, func(i, j int) bool { return ms[i].ID < ms[j].ID })
		out = append(out, ms...)
	}
	return out, nil
}

// limitListing is the set as one line per id: group, id, class, platform, ledger stage.
func limitListing(set []limitRow) string {
	var b strings.Builder
	for _, r := range set {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\n", r.Group.Num, r.ID, r.Class, r.Platform, r.Stage)
	}
	return b.String()
}

var classNames = map[string]string{"platform-limit": "platform limit", "scope-boundary": "scope boundary", "unresolved": "unresolved"}

// renderLimitPage writes the page text of one group, with one anchor per id.
func renderLimitPage(g limitGroup, set []limitRow) string {
	var rows []limitRow
	count := map[string]int{}
	nPlanned := 0
	for _, r := range set {
		if r.Group.Num == g.Num {
			rows = append(rows, r)
			count[r.Class]++
			if _, ok := planned(r.ID); ok {
				nPlanned++
			}
		}
	}
	var b strings.Builder
	b.WriteString("<!-- Generated by `harness-trace limits` from trace/ledger.jsonl and section 6 of debt/carried-core.md. Edit those, not this page. -->\n")
	if g.Num == d7Group {
		fmt.Fprintf(&b, "# %s\n\n", g.Title)
		fmt.Fprintf(&b, "These %d rows are gaps in the vendor's published contract (tech-spec D-7, M4-C-24). The ledger keeps them unresolved at DH-S-35; this page states what `dsh` does until the vendor publishes the missing fact.\n\n", len(rows))
	} else {
		fmt.Fprintf(&b, "# %s %s: known limits\n\n", g.Num, g.Title)
		fmt.Fprintf(&b, "These %d rows are the known limits of `dsh` in this area (%s). Platform limits: %d. Scope boundaries: %d. A platform limit is a fact of the named platform or third party; a scope boundary is a choice the specification states.\n\n",
			len(rows), limitsStage, count["platform-limit"], count["scope-boundary"])
	}
	if nPlanned > 0 {
		fmt.Fprintf(&b, "%d of these rows describe a feature the area specification places at P2. Such a feature is not in this release: the row is marked **Planned (P2), not in this release**, links the deliverable that will ship it, and states the limit the feature will have then, not behaviour of the shipped product.\n\n", nPlanned)
	}
	b.WriteString("| Unit | Class | Platform | The limit | Record |\n|---|---|---|---|---|\n")
	for _, r := range rows {
		spec := strings.SplitN(r.Spec, "#", 2)[0]
		name := strings.TrimSuffix(filepath.Base(spec), ".md")
		text := r.Text
		if seen := d7Seen[r.ID]; seen != "" && g.Num == d7Group {
			text += " " + seen
		}
		text = cell(text)
		if p, ok := planned(r.ID); ok {
			text = fmt.Sprintf("**Planned (P2), not in this release** ([%s](../%s#%s)). %s", strings.ToUpper(p.Design), spec, p.Design, text)
		}
		fmt.Fprintf(&b, "| <a id=\"%s\"></a>`%s` | %s | %s | %s | [%s](../%s) |\n", r.ID, r.ID, classNames[r.Class], r.Platform, text, name, spec)
	}
	return b.String()
}

// loadLimits builds the set from the committed ledger and register.
func loadLimits(c config) ([]limitRow, error) {
	rows, bad, err := readJSONL[Row](filepath.Join(c.trace, "ledger.jsonl"))
	if err != nil {
		return nil, err
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("ledger is corrupt: %s", bad[0])
	}
	platforms, err := readPlatforms(filepath.Join(c.docs, "debt", "carried-core.md"))
	if err != nil {
		return nil, err
	}
	return buildLimits(rows, platforms)
}

// runLimits prints the set and writes the pages of the named groups (all when empty).
func runLimits(c config, groups string) error {
	known := map[string]bool{}
	for _, g := range limitGroups {
		known[g.Num] = true
	}
	want := map[string]bool{}
	for _, g := range strings.Split(groups, ",") {
		if g = strings.TrimSpace(g); g != "" {
			if !known[g] {
				return fmt.Errorf("unknown group %q (want 47.1..47.15 or D-7)", g)
			}
			want[g] = true
		}
	}
	set, err := loadLimits(c)
	if err != nil {
		return err
	}
	dir := filepath.Join(c.docs, "limits")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, g := range limitGroups {
		if len(want) > 0 && !want[g.Num] {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, g.Slug+".md"), []byte(renderLimitPage(g, set)), 0o644); err != nil {
			return err
		}
	}
	fmt.Print(limitListing(set))
	fmt.Fprintf(os.Stderr, "publication set: %d ids\n", len(set))
	return nil
}

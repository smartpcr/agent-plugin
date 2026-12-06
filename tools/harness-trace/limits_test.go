package main

import (
	"flag"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/limits/set.golden from the committed ledger")

// repoConfig points at the checkout these tests run in. They read the committed
// ledgers and pages under docs/harness, and the harness-trace job of
// .github/workflows/ci.yml runs them on every push and pull request.
func repoConfig(t *testing.T) config {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	c := config{repo: root, docs: filepath.Join(root, "docs", "harness")}
	c.trace = filepath.Join(c.docs, "trace")
	return c
}

func committedLimits(t *testing.T) []limitRow {
	t.Helper()
	set, err := loadLimits(repoConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// The listing of the set built from the committed ledger is the golden file.
func TestLimitsSetEqualsGolden(t *testing.T) {
	got := limitListing(committedLimits(t))
	path := filepath.Join("testdata", "limits", "set.golden")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("the publication set differs from %s; rerun with -update and review the diff", path)
	}
}

// Per-area counts are the ledger's (Stage 9.3 and 9.4). 47.14 holds 15, not the 16 of the
// first audit: DH-ADR-41 resolved UP-DEBT-limit.packages.account.deepseek-account.1.
func TestLimitsAreaCounts(t *testing.T) {
	set := committedLimits(t)
	got := map[string]int{}
	class := map[string]int{}
	ids := map[string]bool{}
	for _, r := range set {
		got[r.Group.Num]++
		class[r.Class]++
		ids[r.ID] = true
	}
	want := map[string]int{
		"47.1": 6, "47.2": 3, "47.3": 5, "47.4": 5, "47.5": 8, "47.6": 20, "47.7": 14, "47.8": 8,
		"47.9": 26, "47.10": 13, "47.11": 30, "47.12": 19, "47.13": 3, "47.14": 15, "47.15": 2, d7Group: 2,
	}
	for _, g := range limitGroups {
		if got[g.Num] != want[g.Num] {
			t.Errorf("%s %s: %d rows, want %d", g.Num, g.Title, got[g.Num], want[g.Num])
		}
	}
	if len(set) != 179 || len(ids) != 179 {
		t.Errorf("set has %d rows and %d unique ids, want 177 + 2 = 179", len(set), len(ids))
	}
	if class["platform-limit"] != 44 || class["scope-boundary"] != 133 || class["unresolved"] != 2 {
		t.Errorf("classes %v, want 44 platform limits, 133 scope boundaries and 2 unresolved", class)
	}
}

// The D-7 rows are members of the set exactly once, keep their ledger stage and carry the
// vendor-gap descriptions onto their page.
func TestLimitsD7RowsArePublishedOnce(t *testing.T) {
	set := committedLimits(t)
	words := map[string]string{d7Units[0]: "reasoning effort levels in the vendor's model listing", d7Units[1]: "vendor business failure is shown with its numeric code"}
	for _, id := range d7Units {
		var hits []limitRow
		for _, r := range set {
			if r.ID == id {
				hits = append(hits, r)
			}
		}
		if len(hits) != 1 {
			t.Fatalf("%s appears %d times in the set", id, len(hits))
		}
		r := hits[0]
		if r.Group.Num != d7Group || r.Group.Title != "Vendor contract gaps (D-7)" || r.Stage != "DH-S-35" || r.Class != "unresolved" {
			t.Errorf("%s: group %s, stage %s, class %s", id, r.Group.Title, r.Stage, r.Class)
		}
		page := renderLimitPage(r.Group, set)
		if !strings.Contains(page, `<a id="`+id+`">`) || !strings.Contains(page, words[id]) {
			t.Errorf("the D-7 page lacks the anchor or the description of %s:\n%s", id, page)
		}
	}
}

func injectedLedger() []Row {
	return []Row{
		{Unit: "UP-DEBT-limit.packages.subagent.subagent.3", Stage: limitsStage, Class: "scope-boundary", Spec: "areas/subagent-team.md", Agent: "K1"},
		{Unit: "UP-DEBT-found.Q3.1", Stage: limitsStage, Class: "scope-boundary", Spec: "areas/sandbox-ssh.md", Agent: "Q3"},
		{Unit: "UP-DEBT-limit.packages.lsp.tool-lsp.2", Stage: limitsStage, Class: "platform-limit", Spec: "areas/mcp-lsp-web-connector.md", Agent: "K1"},
		{Unit: d7Units[0], Stage: "DH-S-35", Class: "unresolved", Spec: "areas/llm.md", Agent: "K1"},
		{Unit: d7Units[1], Stage: "DH-S-35", Class: "unresolved", Spec: "areas/interaction-credentials.md", Agent: "K1"},
		{Unit: "UP-DEBT-limit.packages.other.thing.1", Stage: "DH-S-35", Class: "unresolved", Spec: "areas/llm.md", Agent: "K1"},
	}
}

// The builder reads merged rows, so a row from a non-K1 fragment is a member; a builder
// fed only K1 rows is one row short, and the row it lacks is UP-DEBT-found.Q3.1 (TC-38).
func TestLimitsReadTheMergedLedger(t *testing.T) {
	platforms := map[string]string{"UP-DEBT-limit.packages.lsp.tool-lsp.2": "any"}
	rows := injectedLedger()
	set, err := buildLimits(rows, platforms)
	if err != nil {
		t.Fatal(err)
	}
	if len(set) != 5 || !strings.Contains(limitListing(set), "47.7\tUP-DEBT-found.Q3.1\t") {
		t.Fatalf("merged set:\n%s", limitListing(set))
	}
	var k1 []Row
	for _, r := range rows {
		if r.Agent == "K1" {
			k1 = append(k1, r)
		}
	}
	only, err := buildLimits(k1, platforms)
	if err != nil || len(only) != len(set)-1 {
		t.Fatalf("K1-only set has %d rows (%v), want %d", len(only), err, len(set)-1)
	}
	have := map[string]bool{}
	for _, r := range only {
		have[r.ID] = true
	}
	var missing []string
	for _, r := range set {
		if !have[r.ID] {
			missing = append(missing, r.ID)
		}
	}
	if len(missing) != 1 || missing[0] != "UP-DEBT-found.Q3.1" {
		t.Errorf("K1-only set lacks %v, want exactly [UP-DEBT-found.Q3.1]", missing)
	}
}

func TestLimitsRefuseABrokenSet(t *testing.T) {
	cases := []struct {
		name, want string
		edit       func([]Row, map[string]string) []Row
	}{
		{"D-7 row restaged to DH-S-47", "duplicate id", func(r []Row, _ map[string]string) []Row {
			r[3].Stage = limitsStage
			return r
		}},
		// TC-38: a D-7 list naming one id twice fails instead of reporting one row too many.
		{"D-7 id listed twice", "duplicate id " + d7Units[0], func(r []Row, _ map[string]string) []Row {
			d7Units = []string{d7Units[0], d7Units[1], d7Units[0]}
			return r
		}},
		{"unknown area", "is not a known-limits area", func(r []Row, _ map[string]string) []Row {
			r[0].Spec = "areas/nowhere.md"
			return r
		}},
		{"D-7 row missing", "is not in the ledger", func(r []Row, _ map[string]string) []Row { return r[:3] }},
		{"platform limit unregistered", "without a row in register section 6", func(r []Row, platforms map[string]string) []Row {
			delete(platforms, "UP-DEBT-limit.packages.lsp.tool-lsp.2")
			return r
		}},
	}
	saved := d7Units
	t.Cleanup(func() { d7Units = saved })
	for _, c := range cases {
		d7Units = saved
		platforms := map[string]string{"UP-DEBT-limit.packages.lsp.tool-lsp.2": "any"}
		if _, err := buildLimits(c.edit(injectedLedger(), platforms), platforms); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want an error with %q, got %v", c.name, c.want, err)
		}
	}
}

// An unknown -groups entry fails before any page is written, so a typo cannot pass as success.
func TestRunLimitsRefusesAnUnknownGroup(t *testing.T) {
	docs := t.TempDir()
	c := config{docs: docs, trace: filepath.Join(docs, "trace")}
	for _, groups := range []string{"47.16", "47,14", "47.9, D7"} {
		if err := runLimits(c, groups); err == nil || !strings.Contains(err.Error(), "unknown group") {
			t.Errorf("-groups %q: want an unknown group error, got %v", groups, err)
		}
	}
	if _, err := os.Stat(filepath.Join(docs, "limits")); !os.IsNotExist(err) {
		t.Errorf("limits directory was created for an unknown group: %v", err)
	}
}

// Rows of a P2 feature are marked planned on their page, the feature is P2 in the row's
// area specification, and its package is in fact absent from the product. Once the
// package lands, or the specification raises the deliverable, this fails and the mark
// must go.
func TestPlannedFeaturesAreNotShipped(t *testing.T) {
	c := repoConfig(t)
	set := committedLimits(t)
	for _, p := range limitPlanned {
		if _, err := os.Stat(filepath.Join(c.repo, filepath.FromSlash(p.Dir))); err == nil {
			t.Errorf("%s ships; drop its planned mark for %s", p.Dir, p.Unit)
		}
		var spec string
		for _, r := range set {
			if q, ok := planned(r.ID); ok && q == p {
				spec = strings.SplitN(r.Spec, "#", 2)[0]
			}
		}
		if spec == "" {
			t.Errorf("planned mark %s matches no row of the set", p.Unit)
			continue
		}
		b, err := os.ReadFile(filepath.Join(c.docs, filepath.FromSlash(spec)))
		if err != nil {
			t.Fatal(err)
		}
		_, sec, ok := strings.Cut(string(b), `<a id="`+p.Design+`"></a>`)
		if !ok {
			t.Errorf("%s has no deliverable %s", spec, p.Design)
			continue
		}
		sec, _, _ = strings.Cut(sec, "<a id=")
		if !strings.Contains(sec, "**Priority.** P2") {
			t.Errorf("%s#%s is no longer P2; drop its planned mark for %s", spec, p.Design, p.Unit)
		}
		if !strings.Contains(sec, path.Base(p.Dir)+"`") {
			t.Errorf("%s#%s does not name the package %s", spec, p.Design, p.Dir)
		}
	}
	// The planned rows per page: 47.9 the external subagent providers; 47.12 connectors,
	// language servers and model-backed search; 47.13 browser and computer use; 47.15
	// open-in-app and product event reporting.
	want := map[string]int{"47.9": 16, "47.12": 6, "47.13": 2, "47.15": 2}
	for _, g := range limitGroups {
		page := strings.Split(renderLimitPage(g, set), "\n")
		n := 0
		for _, r := range set {
			if r.Group.Num != g.Num {
				continue
			}
			line := ""
			for _, l := range page {
				if strings.Contains(l, `<a id="`+r.ID+`">`) {
					line = l
				}
			}
			_, isPlanned := planned(r.ID)
			if got := strings.Contains(line, "**Planned (P2), not in this release**"); got != isPlanned {
				t.Errorf("%s: planned mark on page = %v, want %v", r.ID, got, isPlanned)
			}
			if isPlanned {
				n++
			}
		}
		if n != want[g.Num] {
			t.Errorf("%s: %d planned rows, want %d", g.Num, n, want[g.Num])
		}
	}
	if _, ok := planned("UP-DEBT-limit.packages.subagent.subagent.30"); ok {
		t.Error("an exact planned id must not match a longer id")
	}
}

// Every committed page is the page the builder renders; the Stage 9.4 pages must exist.
func TestLimitPagesMatchTheSet(t *testing.T) {
	c := repoConfig(t)
	set := committedLimits(t)
	required := map[string]bool{"47.9": true, "47.10": true, "47.11": true, "47.12": true, "47.13": true, "47.14": true, "47.15": true, d7Group: true}
	for _, g := range limitGroups {
		b, err := os.ReadFile(filepath.Join(c.docs, "limits", g.Slug+".md"))
		if os.IsNotExist(err) && !required[g.Num] {
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", g.Num, err)
			continue
		}
		if strings.ReplaceAll(string(b), "\r\n", "\n") != renderLimitPage(g, set) {
			t.Errorf("docs/harness/limits/%s.md is stale; run `harness-trace limits -groups %s`", g.Slug, g.Num)
		}
	}
}

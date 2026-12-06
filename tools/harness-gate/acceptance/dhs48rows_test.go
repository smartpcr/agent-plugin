package acceptance

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestS48ScenariosAreUniqueAndIndexed(t *testing.T) {
	x, err := ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	required, err := x.Required(S48Stage)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range S48Scenarios() {
		if seen[s.ID] {
			t.Errorf("%s listed twice", s.ID)
		}
		seen[s.ID] = true
		if _, ok := S32Row(s.ID); ok {
			t.Errorf("%s is both a DH-S-32 and a DH-S-48 row; AcceptanceRow.Services keys its extras on the ID", s.ID)
		}
		if _, ok := s39Extra[s.ID]; ok || slices.ContainsFunc(S39Scenarios, func(o S39Scenario) bool { return o.ID == s.ID }) {
			t.Errorf("%s is both a DH-S-39 and a DH-S-48 row", s.ID)
		}
		if !slices.Contains(required, s.ID) {
			t.Errorf("%s is not in the index's %s entry", s.ID, S48Stage)
			continue
		}
		if e, _ := x.Entry(s.ID); e.Credential != s.Credential {
			t.Errorf("%s: index credential %s, row %s", s.ID, e.Credential, s.Credential)
		}
		if !s.Linux && !s.Windows {
			t.Errorf("%s has no gate half", s.ID)
		}
		if s.Safari && !s.Browser {
			t.Errorf("%s has a Safari half but drives no browser", s.ID)
		}
	}
}

func TestS48ChatRowsCoverStage(t *testing.T) {
	steps := map[string][]string{
		"48.1":  {"DH-E-JOBS-6"},
		"48.6":  {"DH-E-UICHAT-1", "DH-E-LEXICAL-1"},
		"48.7":  {"DH-E-UICHAT-2", "DH-E-UICHAT-3", "DH-E-UICHAT-4"},
		"48.8":  {"DH-E-UICONV-3", "DH-E-UICONV-6", "DH-E-JOBS-5"},
		"48.9":  {"DH-E-BUNDLE-1", "DH-E-BUNDLE-2"},
		"48.10": {"DH-E-VIEW-6", "DH-E-LLM-5"},
	}
	for step, want := range steps {
		if got := S48StepIDs(step); !slices.Equal(got, want) {
			t.Errorf("step %s rows %v, want %v", step, got, want)
		}
	}
	for _, id := range []string{"DH-E-UICHAT-1", "DH-E-LEXICAL-1", "DH-E-UICHAT-2"} {
		s, _ := S48ScenarioOf(id)
		if !s.Safari || s.Firefox == "" {
			t.Errorf("%s names every engine: want a Safari half and a Firefox checklist item, got %+v", id, s)
		}
	}
	if s, _ := S48ScenarioOf("DH-E-LEXICAL-1"); !strings.Contains(s.Firefox, "input method") {
		t.Errorf("LEXICAL-1 Firefox item %q does not name the input method", s.Firefox)
	}
}

func TestS48RowServices(t *testing.T) {
	cases := []struct {
		id, lane string
		want     []Service
	}{
		{"DH-E-UICHAT-1", "wsl", []Service{ServiceLinuxWSL, ServiceChromium}},
		{"DH-E-JOBS-6", "win", []Service{ServiceWindowsHost, ServiceCleanVM}},
		{"DH-E-JOBS-5", "win", []Service{ServiceWindowsHost, ServiceRouteClaude, ServiceChromium}},
		{"DH-E-LLM-5", "wsl", []Service{ServiceLinuxWSL, ServiceRouteClaude, ServiceChromium, ServiceLoggingProxy}},
	}
	for _, c := range cases {
		rows, err := SelectS48(c.lane, []string{c.id})
		if err != nil || len(rows) != 1 {
			t.Fatalf("SelectS48(%s, %s) = %v, %v", c.lane, c.id, rows, err)
		}
		if got := rows[0].Services(RouteClaudeCode); !slices.Equal(got, c.want) {
			t.Errorf("%s on %s: services %v, want %v", c.id, c.lane, got, c.want)
		}
	}
}

func TestSelectS48Refusals(t *testing.T) {
	for _, c := range []struct {
		lane string
		ids  []string
		want string
	}{
		{"wsl", []string{"DH-E-NOPE-1"}, "DH-E-NOPE-1"},
		{"wsl", []string{"DH-E-JOBS-6"}, "DH-E-JOBS-6"},
	} {
		if rows, err := SelectS48(c.lane, c.ids); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("SelectS48(%s, %v) = %v, %v; want an error naming %s", c.lane, c.ids, rows, err, c.want)
		}
	}
	all, err := SelectS48("wsl", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range all {
		if r.ID == "DH-E-JOBS-6" || r.Lane != "wsl" {
			t.Errorf("wsl selection holds %s on %s", r.ID, r.Lane)
		}
	}
}

func TestSelectStep(t *testing.T) {
	all, err := SelectS48("win", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := SelectStep(all, "48.6", nil)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{"DH-E-UICHAT-1", "DH-E-LEXICAL-1"}) {
		t.Errorf("step 48.6 on win: %v", ids)
	}

	named, err := SelectS48("win", []string{"DH-E-UICHAT-1", "DH-E-VIEW-6"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SelectStep(named, "48.6", []string{"DH-E-UICHAT-1", "DH-E-VIEW-6"}); err == nil || !strings.Contains(err.Error(), "DH-E-VIEW-6 is a row of step 48.10") {
		t.Errorf("a named row of another step: err %v, want a refusal naming DH-E-VIEW-6", err)
	}
	wsl, _ := SelectS48("wsl", nil)
	if _, err := SelectStep(wsl, "48.1", nil); err == nil {
		t.Error("step 48.1 on wsl has no row; want an error, not an empty run")
	}
}

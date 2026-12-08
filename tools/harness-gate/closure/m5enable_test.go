package closure

import (
	"path/filepath"
	"strings"
	"testing"
)

// The committed M5 enabling table (implementation-plan Stage 1.2): the D-M5-3 rows
// read the credential-policy state, the D-M5-6 rows the public-builds state, every
// macOS cell `disabled (D-M5-2)`, and the lift rows are M5-L-1..M5-L-6.
func TestCommittedM5EnablingTable(t *testing.T) {
	tab, err := ReadM5EnablingTable(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"DH-D-LLM-7", "DH-D-LLM-8", "DH-D-LLM-9", "DH-D-CONNECT-11", "DH-D-STORE-9"} {
		for _, p := range []string{"Windows", "Linux"} {
			if s, ok := tab.State(k, p); !ok || s.State != "disabled (open (credential policy), D-M5-3)" {
				t.Errorf("%s on %s = %q, %v; want disabled (open (credential policy), D-M5-3)", k, p, s.State, ok)
			}
		}
	}
	for _, k := range []string{"DH-D-CLI-8", "DH-D-WEBAPP-10"} {
		for _, p := range []string{"Windows", "Linux"} {
			if s, ok := tab.State(k, p); !ok || s.State != "disabled for public builds (D-M5-6)" {
				t.Errorf("%s on %s = %q, %v; want disabled for public builds (D-M5-6)", k, p, s.State, ok)
			}
		}
	}
	macOS := 0
	for _, f := range tab.Features {
		if f.Platform == "macOS" {
			macOS++
			if f.State != "disabled (D-M5-2)" {
				t.Errorf("line %d: %s on macOS = %q, want disabled (D-M5-2)", f.Line, f.Key, f.State)
			}
		}
	}
	if macOS == 0 || macOS*3 != len(tab.Features) {
		t.Errorf("%d macOS rows of %d feature rows, want one per feature", macOS, len(tab.Features))
	}
	var lifts []string
	for _, l := range tab.Lifts {
		lifts = append(lifts, l.ID)
	}
	if got := strings.Join(lifts, ","); got != "M5-L-1,M5-L-2,M5-L-3,M5-L-4,M5-L-5,M5-L-6" {
		t.Errorf("lift rows %s", got)
	}
}

// ParseM5EnablingTable refuses a table that breaks a fixed row: a credential row read
// enabled, a macOS cell other than D-M5-2, a missing platform and a missing lift row.
func TestParseM5EnablingTableRefuses(t *testing.T) {
	lifts := "## Lifted M4 restrictions\n\n| ID | R | L | D | State | Reason |\n|---|---|---|---|---|---|\n"
	for _, id := range M5LiftIDs {
		lifts += "| " + id + " | r | l | d | pending | x |\n"
	}
	row := func(key, platform, state string) string {
		return "| `" + key + "` f | b | p | " + platform + " | " + state + " | x |\n"
	}
	var ok strings.Builder
	ok.WriteString(lifts + "\n## Per feature and platform\n\n| Feature | B | P | Platform | State | Reason |\n|---|---|---|---|---|---|\n")
	for _, k := range M5CredentialFeatures {
		ok.WriteString(row(k, "Windows", M5CredentialState) + row(k, "Linux", M5CredentialState) + row(k, "macOS", M5MacOSState))
	}
	for _, k := range M5UpdateKeyFeatures {
		ok.WriteString(row(k, "Windows", M5UpdateKeyState) + row(k, "Linux", M5UpdateKeyState) + row(k, "macOS", M5MacOSState))
	}
	good := ok.String() + row("M5-CAP-1", "Windows", "pending") + row("M5-CAP-1", "Linux", "enabled (DH-E-CONTEXT-6, DH-S-58 record)") + row("M5-CAP-1", "macOS", M5MacOSState)
	if _, err := ParseM5EnablingTable(good); err != nil {
		t.Fatalf("valid table: %v", err)
	}
	for name, tc := range map[string]struct{ doc, want string }{
		"credential enabled": {strings.Replace(good, row("DH-D-LLM-7", "Linux", M5CredentialState), row("DH-D-LLM-7", "Linux", "enabled (DH-E-LLM-7, DH-S-58 record)"), 1), "DH-D-LLM-7 on Linux"},
		"macOS enabled":      {strings.Replace(good, row("M5-CAP-1", "macOS", M5MacOSState), row("M5-CAP-1", "macOS", "pending"), 1), "M5-CAP-1 on macOS"},
		"platform missing":   {strings.Replace(good, row("M5-CAP-1", "Linux", "enabled (DH-E-CONTEXT-6, DH-S-58 record)"), "", 1), "M5-CAP-1: want one row per platform"},
		"lift missing":       {strings.Replace(good, "| M5-L-6 | r | l | d | pending | x |\n", "", 1), "5 lift rows, want 6"},
		"unknown state":      {strings.Replace(good, row("M5-CAP-1", "Windows", "pending"), row("M5-CAP-1", "Windows", "on"), 1), `state "on"`},
	} {
		if _, err := ParseM5EnablingTable(tc.doc); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error containing %q", name, err, tc.want)
		}
	}
}

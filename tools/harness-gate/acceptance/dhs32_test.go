package acceptance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The DH-S-32 rows are the 17 IDs of the committed index entry, and each row's
// credential column is the @cred tag of its scenario in e2e-scenarios.md Phase 8;
// an owner-runtime-key row reads none in the index (D-3: no sign-in is checked).
func TestS32RowsMatchIndexAndScenarios(t *testing.T) {
	x, err := ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := x.Required("DH-S-32")
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, r := range S32Rows {
		rows = append(rows, r.ID)
		if !slices.Contains(RowCredentials, r.Credential) {
			t.Errorf("%s: credential %q is not one of the four kinds", r.ID, r.Credential)
		}
		e, _ := x.Entry(r.ID)
		want := r.Credential
		if want == CredentialOwnerKey {
			want = CredentialNone
		}
		if e.Credential != want {
			t.Errorf("%s: index credential %s, row %s (an owner-runtime-key row reads none)", r.ID, e.Credential, r.Credential)
		}
	}
	slices.Sort(ids)
	slices.Sort(rows)
	if len(S32Rows) != 17 || !slices.Equal(ids, rows) {
		t.Errorf("S32Rows %v, want the 17 IDs of the index's DH-S-32 entry %v", rows, ids)
	}

	src, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "stories", "harness-DSH-M4", "e2e-scenarios.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(src), "\r\n", "\n")
	_, phase, _ := strings.Cut(text, "# Phase 8: Core Acceptance on Linux (DH-S-32)")
	phase, _, _ = strings.Cut(phase, "\n# Phase 9")
	tag := regexp.MustCompile(`(?m)^\s*@(DH-E-[A-Z0-9]+-\d+) .*@cred:([a-z-]+)`)
	found := map[string]string{}
	for _, m := range tag.FindAllStringSubmatch(phase, -1) {
		found[m[1]] = m[2]
	}
	for _, r := range S32Rows {
		if got := found[r.ID]; got != string(r.Credential) {
			t.Errorf("%s: e2e-scenarios.md Phase 8 tags @cred:%s, the row %s", r.ID, got, r.Credential)
		}
		browser := regexp.MustCompile(`@` + regexp.QuoteMeta(r.ID) + ` .*@proof:service:chromium`).MatchString(phase)
		if browser != r.Browser {
			t.Errorf("%s: Chromium row %t, e2e-scenarios.md says %t", r.ID, r.Browser, browser)
		}
	}
	if len(found) != 17 {
		t.Errorf("e2e-scenarios.md Phase 8 tags %d scenarios, want 17", len(found))
	}
}

// probeOK answers every service; failing names the services that are missing.
func probeOK(missing ...Service) (ServiceProbe, *[]Service) {
	var asked []Service
	return func(_ context.Context, s Service) error {
		asked = append(asked, s)
		if slices.Contains(missing, s) {
			return errors.New(string(s) + " is not there")
		}
		return nil
	}, &asked
}

func env(kv map[string]string) EnvLookup {
	return func(name string) (string, bool) { v, ok := kv[name]; return v, ok }
}

// Scenario: Missing key fails the preflight. With no key in the injected
// environment, DH-E-LLM-4 records "fail (preflight: owner-runtime-key)", the
// stage stays open, and nothing in the record holds a value.
func TestS32MissingOwnerKeyFailsThePreflight(t *testing.T) {
	rows, err := SelectS32("wsl", []string{"DH-E-LLM-4"})
	if err != nil {
		t.Fatal(err)
	}
	probe, asked := probeOK()
	for _, kv := range []map[string]string{{}, {OwnerKeyEnv: "   "}} {
		got, err := PreflightRows(context.Background(), "wsl", RouteClaudeCode, rows, env(kv), probe)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Ready() || got[0].Result() != "fail (preflight: owner-runtime-key)" {
			t.Fatalf("no key (%q): %+v, want one row fail (preflight: owner-runtime-key)", kv, got)
		}
		if got[0].Credential != CredentialOwnerKey || !strings.Contains(got[0].String(), OwnerKeyEnv) {
			t.Errorf("row line %q: want credential owner-runtime-key and the variable named", got[0])
		}
	}
	if slices.Contains(*asked, ServiceOwnerKey) {
		t.Error("the owner key was asked of the service probe; it is read from the shell alone")
	}
	const key = "owner-test-key-4f1c9a"
	withKey := map[string]string{OwnerKeyEnv: key, OwnerAccountEnv: "owner's DeepSeek API account"}
	got, _ := PreflightRows(context.Background(), "wsl", RouteClaudeCode, rows, env(withKey), probe)
	if !got[0].Ready() || got[0].Result() != "" || strings.Contains(got[0].String(), key) {
		t.Errorf("with the key: %q, want ready and no value in the line", got[0])
	}
	if !strings.HasSuffix(got[0].String(), ": ready; account class: owner's DeepSeek API account") {
		t.Errorf("with the key: %q, want the account class recorded", got[0])
	}
}

// Scenario 32.1: an owner-runtime-key row records the account class of the key,
// never the key. With the key but no class, a multi-line class, or a class that
// holds the key, the row fails its owner-runtime-key preflight and no line holds
// the key; a session row records the route's signed-in account.
func TestS32OwnerAccountClass(t *testing.T) {
	const key = "owner-test-key-4f1c9a"
	rows, _ := SelectS32("wsl", []string{"DH-E-LLM-2", "DH-E-VIEW-3"})
	probe, _ := probeOK()
	for name, class := range map[string]*string{
		"unset":      nil,
		"blank":      ptr("  "),
		"multi-line": ptr("owner's\naccount"),
		"holds key":  ptr("account " + key),
		"too long":   ptr(strings.Repeat("a", maxAccountClass+1)),
	} {
		kv := map[string]string{OwnerKeyEnv: key}
		if class != nil {
			kv[OwnerAccountEnv] = *class
		}
		got, err := PreflightRows(context.Background(), "wsl", RouteCopilot, rows, env(kv), probe)
		if err != nil {
			t.Fatal(err)
		}
		if got[0].Result() != "fail (preflight: owner-runtime-key)" || !strings.Contains(got[0].Reason, OwnerAccountEnv) {
			t.Errorf("%s: %q, want fail (preflight: owner-runtime-key) naming %s", name, got[0], OwnerAccountEnv)
		}
		if strings.Contains(got[0].String(), key) {
			t.Errorf("%s: line %q holds the key", name, got[0])
		}
		if !got[1].Ready() || got[1].Account != "operator's signed-in GitHub Copilot account" {
			t.Errorf("%s: session row %q, want ready on the Copilot account", name, got[1])
		}
	}
	if c := AccountClass(CredentialNone, nil); c != "none (keyless)" {
		t.Errorf("keyless account class %q", c)
	}
}

func ptr(s string) *string { return &s }

// Each row checks its lane's host, its credential, Chromium for 32.6 and 32.10 and
// the logging proxy for UTIL-4; a probe answers once per service, the first failed
// service is the row's result, and a nil probe fails closed.
func TestS32PreflightServices(t *testing.T) {
	all, _ := SelectS32("wsl", nil)
	if len(all) != 16 {
		t.Fatalf("wsl rows %d, want 16 (UTIL-4 runs on win)", len(all))
	}
	probe, asked := probeOK(ServiceChromium)
	got, err := PreflightRows(context.Background(), "wsl", RouteCopilot, all, env(map[string]string{OwnerKeyEnv: "owner-test-key-4f1c9a", OwnerAccountEnv: "owner's test account"}), probe)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range got {
		want := ""
		if p.Row.Browser {
			want = "fail (preflight: chromium)"
		}
		if p.Result() != want {
			t.Errorf("%s: %q, want %q", p.Row.ID, p.Result(), want)
		}
		if p.Row.Credential == CredentialClaude && (p.Credential != CredentialCopilot || !slices.Contains(p.Services, ServiceRouteCopilot)) {
			t.Errorf("%s on the copilot route: credential %s services %v", p.Row.ID, p.Credential, p.Services)
		}
	}
	slices.Sort(*asked)
	if want := []Service{ServiceChromium, ServiceLinuxWSL, ServiceRouteCopilot}; !slices.Equal(*asked, want) {
		t.Errorf("probed %v, want each of %v once", *asked, want)
	}

	util4, _ := SelectS32("win", nil)
	if len(util4) != 1 || util4[0].ID != "DH-E-UTIL-4" || !util4[0].MacOSHalf {
		t.Fatalf("win rows %+v, want DH-E-UTIL-4 alone", util4)
	}
	if s := util4[0].Services(RouteClaudeCode); !slices.Equal(s, []Service{ServiceWindowsHost, ServiceOwnerKey, ServiceLoggingProxy, ServiceSystemProxy}) {
		t.Errorf("UTIL-4 services %v", s)
	}
	got, _ = PreflightRows(context.Background(), "win", RouteClaudeCode, util4, env(map[string]string{OwnerKeyEnv: "owner-test-key-4f1c9a"}), nil)
	if got[0].Result() != "fail (preflight: windows-host)" {
		t.Errorf("nil probe: %q, want the first service failed", got[0].Result())
	}
	if _, err := PreflightRows(context.Background(), "wsl", RouteClaudeCode, util4, nil, probe); err == nil {
		t.Error("a win row on the wsl lane was accepted")
	}
	if _, err := SelectS32("wsl", []string{"DH-E-LLM-3"}); err == nil {
		t.Error("DH-E-LLM-3 selected as a DH-S-32 row")
	}
}

func writeRecord(t *testing.T, dir, name, text string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// Scenario: Secret scan catches a leaked key. A run record holding the injected
// test key fails naming its file and line, never the value; a clean record passes.
func TestSecretScanCatchesALeakedKey(t *testing.T) {
	const key = "dsh-owner-test-0a1b2c3d4e5f"
	secrets := []Secret{{Kind: "owner-runtime-key", Value: key}, {Kind: "call-token", Value: "tok-0123456789abcdef"}}
	clean := t.TempDir()
	writeRecord(t, clean, "DH-S-32.md", "| DH-E-LLM-4 | Linux (WSL) | acceptance | owner-runtime-key | pass |\n")
	writeRecord(t, clean, "logs/llm-4.log", "=== RUN TestProviders\n--- PASS: TestProviders\n")
	if err := CheckSecrets([]string{clean}, secrets); err != nil {
		t.Errorf("clean record: %v", err)
	}

	leaked := t.TempDir()
	writeRecord(t, leaked, "DH-S-32.md", "# DH-S-32\n\nclean line\n")
	log := writeRecord(t, leaked, "logs/llm-4.log", "line one\nrequest x-api-key: "+key+"\n")
	err := CheckSecrets([]string{leaked}, secrets)
	want := filepath.ToSlash(log) + ":2: owner-runtime-key"
	if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), key) {
		t.Errorf("leaked key: %v; want a failure naming %q without the value", err, want)
	}
}

// Token shapes the run never saw are caught too, and a secret too short to scan
// for is refused rather than silently passed.
func TestSecretScanShapes(t *testing.T) {
	dir := t.TempDir()
	for i, line := range []string{
		"Authorization: Bearer abcdefghijklmnop0123",
		"ANTHROPIC_API_KEY=sk-ant-api03-abcdefgh",
		"GH_TOKEN=ghp_0123456789abcdefABCDEF",
		"open http://127.0.0.1:4100/?token=Zm9vYmFyYmF6",
	} {
		p := writeRecord(t, dir, "r.log", line+"\n")
		hits, err := ScanSecrets([]string{p}, nil)
		if err != nil || len(hits) != 1 || hits[0].Line != 1 {
			t.Errorf("shape %d %q: hits %v (%v), want one on line 1", i, line, hits, err)
		}
	}
	p := writeRecord(t, dir, "r.log", "bearer tokens are never logged; sk-ant-... is redacted\n")
	if hits, _ := ScanSecrets([]string{p}, nil); len(hits) != 0 {
		t.Errorf("prose: hits %v, want none", hits)
	}
	if err := CheckSecrets([]string{p}, []Secret{{Kind: "call-token", Value: "abc"}}); err == nil {
		t.Error("a 3-character secret was scanned for")
	}
	if err := CheckSecrets([]string{filepath.Join(dir, "missing")}, nil); err == nil {
		t.Error("a missing path passed the scan")
	}
}

package acceptance

import (
	"fmt"
	"slices"
	"strings"
)

// The DH-S-39 acceptance run (harness:DSH-M4 implementation-plan Stage 7.1;
// e2e-scenarios.md Phase 11): 44 scenarios on the E1..E7 machines. A Linux or
// Windows half is an AcceptanceRow of lane wsl or win whose preflight checks the
// lane's host, its credential and the provided services (architecture TEC-3) the
// scenario uses; a failure records "fail (preflight: <service>)", never a skip,
// and DH-S-39 stays open. A macOS-only scenario, and the macOS half of
// DH-E-MEDIA-2, is recorded NotRunMacOS and never executed (D-2, M4-C-3).

// S39Stage is the impl.md stage of the run.
const S39Stage = "DH-S-39"

// NotRunMacOS is the label of a macOS row (decision D-2), the value of
// closure.ResultMacOSReturnStage.
const NotRunMacOS = "not run (macos-return-stage)"

// The provided services of TEC-3 a DH-S-39 row checks beyond its host and
// credential.
const (
	ServiceSSHScratch    Service = "ssh-scratch-account"
	ServiceLibreOffice   Service = "libreoffice"
	ServiceMCPServers    Service = "mcp-servers"
	ServiceOSKeychain    Service = "os-keychain"
	ServiceACPClient     Service = "acp-client"
	ServicePythonRuntime Service = "python-runtime"
	ServiceCleanVM       Service = "clean-vm"
	// ServiceTLSProxy is the operator's TLS-intercepting proxy of E6 (39.14..39.16).
	ServiceTLSProxy Service = "tls-proxy"
	// ServiceOTLPCollector is the operator's OTLP collector of E6 (DH-E-HOST-11).
	ServiceOTLPCollector Service = "otlp-collector"
)

// S39Scenario is one DH-S-39 scenario: its step, its E-machines, the halves it
// runs (Linux on lane wsl, Windows on lane win), whether a macOS half or the whole
// scenario is recorded NotRunMacOS, its credential column, whether it drives
// Chromium, and the TEC-3 services it uses beyond the host and credential.
type S39Scenario struct {
	ID             string
	Step           string
	Env            string
	Linux, Windows bool
	MacOS          bool
	Credential     Credential
	Browser        bool
	Extra          []Service
}

// MacOSOnly reports whether s has no Linux or Windows half: it is never run.
func (s S39Scenario) MacOSOnly() bool { return !s.Linux && !s.Windows }

// S39Scenarios are the 44 scenarios of DH-S-39 in step order (e2e-scenarios.md
// Phase 11 examples table). E3 (SSH) is the remote world of the "each backend"
// rows; E4 LibreOffice; E5 MCP servers and Chrome; E6 collector and TLS proxy;
// E7 ACP client, CPython and the clean VM.
var S39Scenarios = []S39Scenario{
	{ID: "DH-E-UTIL-2", Step: "39.1", Env: "E6", Linux: true, Credential: CredentialClaude},
	{ID: "DH-E-SANDBOX-2", Step: "39.2", Env: "E2", Linux: true, Credential: CredentialNone},
	{ID: "DH-E-SANDBOX-3", Step: "39.2", Env: "-", MacOS: true},
	{ID: "DH-E-HOST-11", Step: "39.2", Env: "E6", Linux: true, Windows: true, Credential: CredentialNone, Extra: []Service{ServiceOTLPCollector}},
	{ID: "DH-E-SANDBOX-5", Step: "39.3", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialClaude},
	{ID: "DH-E-EXEC-8", Step: "39.3", Env: "E1, E2, E3", Linux: true, Windows: true, Credential: CredentialNone, Extra: []Service{ServiceSSHScratch}},
	{ID: "DH-E-HOST-7", Step: "39.4", Env: "E2", Linux: true, Credential: CredentialClaude},
	{ID: "DH-E-HOST-8", Step: "39.4", Env: "-", MacOS: true},
	{ID: "DH-E-HOST-9", Step: "39.4", Env: "E1", Windows: true, Credential: CredentialClaude},
	{ID: "DH-E-EXEC-2", Step: "39.5", Env: "-", MacOS: true},
	{ID: "DH-E-EXEC-3", Step: "39.5", Env: "E1", Windows: true, Credential: CredentialNone},
	{ID: "DH-E-EXEC-7", Step: "39.5", Env: "E1", Windows: true, Credential: CredentialNone},
	{ID: "DH-E-EXEC-4", Step: "39.6", Env: "E2", Linux: true, Credential: CredentialNone},
	{ID: "DH-E-EXEC-5", Step: "39.6", Env: "-", MacOS: true},
	{ID: "DH-E-EXEC-6", Step: "39.6", Env: "E1", Windows: true, Credential: CredentialNone},
	{ID: "DH-E-TOOLS-2", Step: "39.7", Env: "E1, E2, E3", Linux: true, Windows: true, Credential: CredentialNone, Extra: []Service{ServiceSSHScratch}},
	{ID: "DH-E-TOOLS-3", Step: "39.7", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialNone},
	{ID: "DH-E-TOOLS-4", Step: "39.7", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialNone},
	{ID: "DH-E-CLI-3", Step: "39.7", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialClaude},
	{ID: "DH-E-STORAGE-3", Step: "39.8", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialOwnerKey},
	{ID: "DH-E-JOBS-1", Step: "39.9", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialNone},
	{ID: "DH-E-PTC-2", Step: "39.10", Env: "E1, E2, E3", Linux: true, Windows: true, Credential: CredentialNone, Extra: []Service{ServiceSSHScratch}},
	{ID: "DH-E-PTC-3", Step: "39.10", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialNone},
	{ID: "DH-E-PTC-4", Step: "39.10", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialNone},
	{ID: "DH-E-UICONV-4", Step: "39.11", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true},
	{ID: "DH-E-SDK-2", Step: "39.12", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialNone},
	{ID: "DH-E-BOOT-4", Step: "39.13", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialNone},
	{ID: "DH-E-BUNDLE-5", Step: "39.14", Env: "E6", Linux: true, Windows: true, Credential: CredentialOwnerKey, Extra: []Service{ServiceTLSProxy}},
	{ID: "DH-E-UTIL-1", Step: "39.15", Env: "E6", Linux: true, Windows: true, Credential: CredentialOwnerKey, Extra: []Service{ServiceTLSProxy}},
	{ID: "DH-E-CONNECT-1", Step: "39.16", Env: "E5", Linux: true, Windows: true, Credential: CredentialClaude, Extra: []Service{ServiceMCPServers}},
	{ID: "DH-E-CONNECT-5", Step: "39.16", Env: "E6", Linux: true, Windows: true, Credential: CredentialClaude, Extra: []Service{ServiceTLSProxy}},
	{ID: "DH-E-CONNECT-6", Step: "39.16", Env: "E6", Linux: true, Windows: true, Credential: CredentialOwnerKey, Extra: []Service{ServiceTLSProxy, ServiceOSKeychain}},
	{ID: "DH-E-CONNECT-7", Step: "39.16", Env: "E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceMCPServers}},
	{ID: "DH-E-EXT-1", Step: "39.17", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialClaude},
	{ID: "DH-E-EXT-2", Step: "39.17", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialNone},
	{ID: "DH-E-EXT-4", Step: "39.17", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialClaude},
	{ID: "DH-E-MEDIA-1", Step: "39.18", Env: "E4", Linux: true, Credential: CredentialNone, Extra: []Service{ServiceLibreOffice}},
	{ID: "DH-E-MEDIA-2", Step: "39.18", Env: "E4", Windows: true, MacOS: true, Credential: CredentialNone, Extra: []Service{ServiceLibreOffice}},
	{ID: "DH-E-MEDIA-3", Step: "39.18", Env: "E4", Linux: true, Windows: true, Credential: CredentialNone, Extra: []Service{ServiceLibreOffice}},
	{ID: "DH-E-SDK-3", Step: "39.19", Env: "E7", Linux: true, Windows: true, Credential: CredentialOwnerKey, Extra: []Service{ServiceACPClient}},
	{ID: "DH-E-ACPSDK-1", Step: "39.19", Env: "E7", Linux: true, Windows: true, Credential: CredentialOwnerKey, Extra: []Service{ServiceACPClient}},
	{ID: "DH-E-PYSDK-1", Step: "39.20", Env: "E7", Linux: true, Windows: true, Credential: CredentialOwnerKey, Extra: []Service{ServiceCleanVM, ServicePythonRuntime}},
	{ID: "DH-E-PYSDK-2", Step: "39.20", Env: "E7", Linux: true, Windows: true, Credential: CredentialNone, Extra: []Service{ServiceCleanVM, ServicePythonRuntime}},
	{ID: "DH-E-PYSDK-3", Step: "39.20", Env: "E7", Linux: true, Windows: true, Credential: CredentialNone, Extra: []Service{ServiceCleanVM, ServicePythonRuntime}},
}

// S39ScenarioOf returns the DH-S-39 scenario id.
func S39ScenarioOf(id string) (S39Scenario, bool) {
	i := slices.IndexFunc(S39Scenarios, func(s S39Scenario) bool { return s.ID == id })
	if i < 0 {
		return S39Scenario{}, false
	}
	return S39Scenarios[i], true
}

// s39Extra are the TEC-3 services of the DH-S-39 rows, read by
// AcceptanceRow.Services. No DH-S-32 row shares an ID with a DH-S-39 row
// (TestS39RowsMatchIndexAndScenarios).
var s39Extra = extras(S39Scenarios)

// extras maps each scenario of a stage to its Extra services.
func extras(scenarios []S39Scenario) map[string][]Service {
	out := map[string][]Service{}
	for _, s := range scenarios {
		out[s.ID] = s.Extra
	}
	return out
}

// Rows are the rows of s that run: its Linux half on lane wsl, its Windows half on
// lane win. A macOS-only scenario has none.
func (s S39Scenario) Rows() []AcceptanceRow {
	var out []AcceptanceRow
	for _, half := range []struct {
		on   bool
		lane string
	}{{s.Linux, laneWSL}, {s.Windows, laneWindows}} {
		if half.on {
			out = append(out, AcceptanceRow{ID: s.ID, Step: s.Step, Lane: half.lane, Credential: s.Credential, Browser: s.Browser, MacOSHalf: s.MacOS})
		}
	}
	return out
}

// S39Rows are the rows of DH-S-39 that run, in step order.
func S39Rows() []AcceptanceRow { return stageRows(S39Scenarios) }

// stageRows are the rows of scenarios that run, in their order.
func stageRows(scenarios []S39Scenario) []AcceptanceRow {
	var out []AcceptanceRow
	for _, s := range scenarios {
		out = append(out, s.Rows()...)
	}
	return out
}

// SelectS39 returns the DH-S-39 rows of ids on lane in S39Scenarios order, failing
// for an id that is not a DH-S-39 scenario or is macOS-only (it is recorded
// NotRunMacOS, never run) or has no half on lane: an explicit request is run
// whole or refused, never cut down. An empty ids selects every row of lane.
func SelectS39(lane string, ids []string) ([]AcceptanceRow, error) {
	return selectStageRows(S39Stage, S39Scenarios, lane, ids)
}

// selectStageRows is SelectS39 over the scenarios of stage.
func selectStageRows(stage string, scenarios []S39Scenario, lane string, ids []string) ([]AcceptanceRow, error) {
	var bad []string
	for _, id := range ids {
		i := slices.IndexFunc(scenarios, func(s S39Scenario) bool { return s.ID == id })
		if i < 0 {
			bad = append(bad, id+" is not a "+stage+" scenario")
			continue
		}
		switch s := scenarios[i]; {
		case s.MacOSOnly():
			bad = append(bad, id+" is macOS-only: "+NotRunMacOS)
		case !slices.ContainsFunc(s.Rows(), func(r AcceptanceRow) bool { return r.Lane == lane }):
			bad = append(bad, fmt.Sprintf("%s has no %s half (run it with --lane of its own half)", id, lane))
		}
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("cannot select: %s", strings.Join(bad, "; "))
	}
	var out []AcceptanceRow
	for _, r := range stageRows(scenarios) {
		if r.Lane == lane && (len(ids) == 0 || slices.Contains(ids, r.ID)) {
			out = append(out, r)
		}
	}
	return out, nil
}

// S39Outstanding lists the required DH-S-39 rows whose result is not "pass", as
// "<id> [<lane>]: <result>"; DH-S-39 closes only when it is empty. result gives
// each running row's recorded result ("" when not run). macOS rows are excluded.
func S39Outstanding(result func(AcceptanceRow) string) []string {
	var out []string
	for _, r := range S39Rows() {
		got := result(r)
		if got == "pass" {
			continue
		}
		if got == "" {
			got = "not run"
		}
		out = append(out, fmt.Sprintf("%s [%s]: %s", r.ID, r.Lane, got))
	}
	return out
}

// S39PreflightTable is the preflight table of ids (the index's DH-S-39 entry): one
// line per scenario naming, per half, the services its preflight checks on route,
// "none" when it uses no TEC-3 service beyond its host and credential, and
// NotRunMacOS for a macOS row. An id with no DH-S-39 scenario reads "no preflight".
func S39PreflightTable(ids []string, route Route) string {
	var b strings.Builder
	b.WriteString("scenario | step | env | credential | halves and preflights | extra services\n")
	for _, id := range ids {
		s, ok := S39ScenarioOf(id)
		if !ok {
			fmt.Fprintf(&b, "%s | - | - | - | no preflight | -\n", id)
			continue
		}
		var halves []string
		for _, r := range s.Rows() {
			var names []string
			for _, svc := range r.Services(route) {
				names = append(names, string(svc))
			}
			halves = append(halves, r.Lane+": "+strings.Join(names, ", "))
		}
		if s.MacOS {
			halves = append(halves, "macOS: "+NotRunMacOS)
		}
		extra, cred := "none", string(s.Credential)
		if len(s.Extra) > 0 || s.Browser {
			var names []string
			if s.Browser {
				names = append(names, string(ServiceChromium))
			}
			for _, svc := range s.Extra {
				names = append(names, string(svc))
			}
			extra = strings.Join(names, ", ")
		}
		if s.MacOSOnly() {
			extra, cred = NotRunMacOS, "-"
		}
		fmt.Fprintf(&b, "%s | %s | %s | %s | %s | %s\n", s.ID, s.Step, s.Env, cred, strings.Join(halves, "; "), extra)
	}
	return b.String()
}

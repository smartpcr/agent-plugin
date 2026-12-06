package acceptance

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// The DH-S-32 acceptance run (harness:DSH-M4 implementation-plan Stage 5.1;
// e2e-scenarios.md Phase 8): 17 rows, each with the credential kind of the
// credential column and the services its preflight checks before any scenario
// starts. A service that is not there records the row "fail (preflight:
// <service>)", never a skip (INV-15, TEC-5 rule 3), and the stage stays open.

// CredentialOwnerKey is the owner's run-time API key, the credential kind of a
// DH-S-32 or DH-S-39 row that needs a vendor key (decision D-3, M4-C-4). It is a
// column of an acceptance row, never of the index: the index records such an
// entry as none, since no sign-in is checked for it. The owner types the key into
// the tester's shell as OwnerKeyEnv; it is never a CI secret, file or log line.
const CredentialOwnerKey Credential = "owner-runtime-key"

// OwnerKeyEnv is the tester's shell variable holding the owner's run-time key.
const OwnerKeyEnv = "DSH_OWNER_RUNTIME_KEY"

// OwnerAccountEnv is the tester's shell variable naming the account class of the
// owner's key (for example "owner's DeepSeek API account"). An owner-runtime-key
// row records it with the credential kind, never the key (M4-C-4, evidence README).
const OwnerAccountEnv = "DSH_OWNER_ACCOUNT_CLASS"

// maxAccountClass bounds the account class: a short label, not a pasted blob.
const maxAccountClass = 120

// RowCredentials are the values of an acceptance row's credential column.
var RowCredentials = []Credential{CredentialNone, CredentialClaude, CredentialCopilot, CredentialOwnerKey}

// Service is a provided service an acceptance row's preflight checks.
type Service string

const (
	ServiceLinuxWSL     Service = "linux-wsl"
	ServiceWindowsHost  Service = "windows-host"
	ServiceRouteClaude  Service = "model-route-claude-code"
	ServiceRouteCopilot Service = "model-route-copilot"
	ServiceChromium     Service = "chromium"
	ServiceOwnerKey     Service = "owner-runtime-key"
	ServiceLoggingProxy Service = "logging-proxy"
	// ServiceSystemProxy is the DH-E-UTIL-4 precondition that the proxy is set only
	// in the OS network settings (WinINET on Windows) and names the logging proxy.
	ServiceSystemProxy Service = "system-proxy"
)

const laneWSL, laneWindows = "wsl", "win"

// Lanes are the lanes of an acceptance run: the WSL lane, and native Windows for
// the rows that prove Windows behaviour (DH-E-UTIL-4).
var Lanes = []string{laneWSL, laneWindows}

// Route is the signed-in client route a run's signed-in rows use: Claude Code or
// the GitHub Copilot CLI. Its preflight is one tiny completion on that route.
type Route string

const (
	RouteClaudeCode Route = "claude-code"
	RouteCopilot    Route = "copilot"
)

// Service is the preflight service of r.
func (r Route) Service() Service {
	if r == RouteCopilot {
		return ServiceRouteCopilot
	}
	return ServiceRouteClaude
}

// Credential is the credential kind a signed-in row records on route r.
func (r Route) Credential() Credential {
	if r == RouteCopilot {
		return CredentialCopilot
	}
	return CredentialClaude
}

// OnRoute is a copy of x whose signed-in entries (claude-session or
// copilot-session) read route's credential: the index records one session
// credential per row, and a DH-S-32 run on --route copilot checks and records
// copilot-session for it. x is not changed.
func (x *Index) OnRoute(route Route) *Index {
	out := &Index{BuiltThrough: x.BuiltThrough, Stages: slices.Clone(x.Stages)}
	for i, s := range out.Stages {
		out.Stages[i].Scenarios = slices.Clone(s.Scenarios)
		for j, e := range out.Stages[i].Scenarios {
			if e.Credential == CredentialClaude || e.Credential == CredentialCopilot {
				out.Stages[i].Scenarios[j].Credential = route.Credential()
			}
		}
	}
	return out
}

// ParseRoute returns the route value names.
func ParseRoute(value string) (Route, error) {
	switch r := Route(value); r {
	case RouteClaudeCode, RouteCopilot:
		return r, nil
	}
	return "", fmt.Errorf("route %q is neither %s nor %s", value, RouteClaudeCode, RouteCopilot)
}

// AcceptanceRow is one row of an acceptance stage: its scenario, the impl.md step
// that runs it, the lane it runs on, its credential column (claude-session stands
// for the signed-in route the run uses), and whether it drives Chromium (E5).
type AcceptanceRow struct {
	ID         string
	Step       string
	Lane       string
	Credential Credential
	Browser    bool
	// MacOSHalf is set on a row whose macOS half is recorded "not run
	// (macos-return-stage)" by decision D-2 (M4-C-3); the row itself is the other half.
	MacOSHalf bool
}

// S32Rows are the 17 rows of DH-S-32 (e2e-scenarios.md Phase 8; implementation-plan
// Stages 5.2 and 5.3), in step order.
var S32Rows = []AcceptanceRow{
	{ID: "DH-E-LLM-2", Step: "32.1", Lane: laneWSL, Credential: CredentialOwnerKey},
	{ID: "DH-E-LLM-4", Step: "32.1", Lane: laneWSL, Credential: CredentialOwnerKey},
	{ID: "DH-E-VIEW-3", Step: "32.2", Lane: laneWSL, Credential: CredentialClaude},
	{ID: "DH-E-CONTEXT-1", Step: "32.3", Lane: laneWSL, Credential: CredentialClaude},
	{ID: "DH-E-CONTEXT-3", Step: "32.3", Lane: laneWSL, Credential: CredentialClaude},
	{ID: "DH-E-CONTEXT-4", Step: "32.3", Lane: laneWSL, Credential: CredentialOwnerKey},
	{ID: "DH-E-UTIL-4", Step: "32.3", Lane: laneWindows, Credential: CredentialOwnerKey, MacOSHalf: true},
	{ID: "DH-E-CONTEXT-5", Step: "32.4", Lane: laneWSL, Credential: CredentialClaude},
	{ID: "DH-E-PTC-5", Step: "32.5", Lane: laneWSL, Credential: CredentialClaude},
	{ID: "DH-E-UICONV-5", Step: "32.6", Lane: laneWSL, Credential: CredentialNone, Browser: true},
	{ID: "DH-E-JOBS-3", Step: "32.7", Lane: laneWSL, Credential: CredentialClaude},
	{ID: "DH-E-JOBS-4", Step: "32.8", Lane: laneWSL, Credential: CredentialClaude},
	{ID: "DH-E-SUBAGENT-1", Step: "32.9", Lane: laneWSL, Credential: CredentialClaude},
	{ID: "DH-E-SUBAGENT-2", Step: "32.9", Lane: laneWSL, Credential: CredentialClaude},
	{ID: "DH-E-SUBAGENT-6", Step: "32.9", Lane: laneWSL, Credential: CredentialClaude},
	{ID: "DH-E-SUBAGENT-3", Step: "32.10", Lane: laneWSL, Credential: CredentialClaude, Browser: true},
	{ID: "DH-E-PTC-1", Step: "32.11", Lane: laneWSL, Credential: CredentialClaude},
}

// S32Row returns the DH-S-32 row of scenario id.
func S32Row(id string) (AcceptanceRow, bool) {
	i := slices.IndexFunc(S32Rows, func(r AcceptanceRow) bool { return r.ID == id })
	if i < 0 {
		return AcceptanceRow{}, false
	}
	return S32Rows[i], true
}

// CredentialOn is the credential kind r records when its run uses route: a
// signed-in row records the route's session, every other row its own column.
func (r AcceptanceRow) CredentialOn(route Route) Credential {
	if r.Credential == CredentialClaude || r.Credential == CredentialCopilot {
		return route.Credential()
	}
	return r.Credential
}

// Services are the services r's preflight checks on route, in the order a failure
// is named: the lane's host, the credential (the owner key or the signed-in
// route's tiny completion), Chromium for a browser row, the logging proxy and
// the system-settings proxy (WinINET) of the Windows proxy row, the TEC-3
// services of a DH-S-39 row (S39Scenario.Extra), and the release candidate and
// own services of a DH-S-48 row (s48Extra).
func (r AcceptanceRow) Services(route Route) []Service {
	var out []Service
	if r.Lane == laneWindows {
		out = append(out, ServiceWindowsHost)
	} else {
		out = append(out, ServiceLinuxWSL)
	}
	switch r.CredentialOn(route) {
	case CredentialOwnerKey:
		out = append(out, ServiceOwnerKey)
	case CredentialClaude, CredentialCopilot:
		out = append(out, route.Service())
	}
	if r.Browser {
		out = append(out, ServiceChromium)
	}
	if r.ID == "DH-E-UTIL-4" {
		out = append(out, ServiceLoggingProxy, ServiceSystemProxy)
	}
	out = append(out, s39Extra[r.ID]...)
	return append(out, s48Extra[r.ID]...)
}

// AccountClass is the account class a row of credential c records: the owner's
// label from OwnerAccountEnv for owner-runtime-key, the operator's signed-in
// account for a session, and none for a keyless row. It never holds a value.
func AccountClass(c Credential, lookup EnvLookup) string {
	switch c {
	case CredentialOwnerKey:
		if lookup != nil {
			if v, ok := lookup(OwnerAccountEnv); ok {
				return strings.TrimSpace(v)
			}
		}
		return ""
	case CredentialClaude:
		return "operator's signed-in Claude Code account"
	case CredentialCopilot:
		return "operator's signed-in GitHub Copilot account"
	}
	return "none (keyless)"
}

// OwnerAccountPreflight checks the account class an owner-runtime-key row records:
// set, one short line, and not holding the key. Its error never holds either value.
func OwnerAccountPreflight(lookup EnvLookup) error {
	class := AccountClass(CredentialOwnerKey, lookup)
	switch {
	case class == "":
		return fmt.Errorf("%s is not set in the tester's shell: an owner-runtime-key row records the account class of the key (for example \"owner's DeepSeek API account\"), never the key", OwnerAccountEnv)
	case len(class) > maxAccountClass || strings.ContainsAny(class, "\r\n|"):
		return fmt.Errorf("%s is not a one-line label of at most %d characters without '|'", OwnerAccountEnv, maxAccountClass)
	}
	if key, ok := lookup(OwnerKeyEnv); ok {
		if key = strings.TrimSpace(key); key != "" && strings.Contains(class, key) {
			return fmt.Errorf("%s holds the value of %s: the record names the account class, never the key (M4-C-4)", OwnerAccountEnv, OwnerKeyEnv)
		}
	}
	return nil
}

// ServiceProbe checks that service is there on this host; nil means it is. The
// owner key is never probed through it: OwnerKeyPreflight reads it.
type ServiceProbe func(ctx context.Context, service Service) error

// EnvLookup reads one variable of the tester's shell (os.LookupEnv in the
// runner; an injected map in tests). Nothing else is a source of the owner key:
// no inputs file, configuration layer or CI secret (D-3, M4-C-4).
type EnvLookup func(name string) (string, bool)

// OwnerKeyPreflight is the D-3 owner-runtime-key preflight: it passes only when
// the tester's shell holds a non-empty OwnerKeyEnv. It fails, never skips, when
// the key is absent, and its error never holds the value.
func OwnerKeyPreflight(lookup EnvLookup) error {
	if lookup != nil {
		if v, ok := lookup(OwnerKeyEnv); ok && strings.TrimSpace(v) != "" {
			return nil
		}
	}
	return fmt.Errorf("%s is not set in the tester's shell: the owner types the run-time key there on an owner-approved machine (D-3, M4-C-4); it is never read from a file or a CI secret", OwnerKeyEnv)
}

// RowPreflight is what the preflight found for one row: the services it checked,
// the first that failed and why (empty when every one is there), and the
// credential kind and account class the row records.
type RowPreflight struct {
	Row        AcceptanceRow
	Credential Credential
	Account    string
	Services   []Service
	Failed     Service
	Reason     string
}

// Ready reports whether every service of the row is there, so its scenario may run.
func (p RowPreflight) Ready() bool { return p.Failed == "" }

// Result is the row's recorded result after a failed preflight, "fail (preflight:
// <service>)"; "" when the row is ready and its scenario decides the result.
func (p RowPreflight) Result() string {
	if p.Ready() {
		return ""
	}
	return "fail (preflight: " + string(p.Failed) + ")"
}

// String is the record line of p; it names the credential kind and, once ready,
// the account class, never a value.
func (p RowPreflight) String() string {
	names := make([]string, len(p.Services))
	for i, s := range p.Services {
		names[i] = string(s)
	}
	head := fmt.Sprintf("%s (step %s, lane %s, credential %s): preflight %s", p.Row.ID, p.Row.Step, p.Row.Lane, p.Credential, strings.Join(names, ", "))
	if p.Ready() {
		return head + ": ready; account class: " + p.Account
	}
	return head + ": " + p.Result() + ": " + p.Reason
}

// PreflightRows runs the preflight of each selected row on route before any
// scenario starts. Each service is checked once per run (a probe answers for
// every row that needs it); the owner key is read through lookup alone. A nil
// probe fails every probed service, so nothing runs unchecked. A row of another
// lane than lane is an error: it is never silently dropped.
func PreflightRows(ctx context.Context, lane string, route Route, rows []AcceptanceRow, lookup EnvLookup, probe ServiceProbe) ([]RowPreflight, error) {
	if !slices.Contains(Lanes, lane) {
		return nil, fmt.Errorf("lane %q is neither %s", lane, strings.Join(Lanes, " nor "))
	}
	var wrong []string
	for _, r := range rows {
		if r.Lane != lane {
			wrong = append(wrong, fmt.Sprintf("%s runs on lane %s", r.ID, r.Lane))
		}
	}
	if len(wrong) > 0 {
		return nil, fmt.Errorf("not rows of lane %s: %s", lane, strings.Join(wrong, "; "))
	}
	seen := map[Service]error{}
	check := func(s Service) error {
		if err, ok := seen[s]; ok {
			return err
		}
		var err error
		switch {
		case s == ServiceOwnerKey:
			if err = OwnerKeyPreflight(lookup); err == nil {
				err = OwnerAccountPreflight(lookup)
			}
		case probe == nil:
			err = fmt.Errorf("no %s preflight is configured, so it cannot be checked", s)
		default:
			err = probe(ctx, s)
		}
		seen[s] = err
		return err
	}
	out := make([]RowPreflight, 0, len(rows))
	for _, r := range rows {
		p := RowPreflight{Row: r, Credential: r.CredentialOn(route), Services: r.Services(route)}
		for _, s := range p.Services {
			if err := check(s); err != nil {
				p.Failed, p.Reason = s, err.Error()
				break
			}
		}
		if p.Ready() {
			p.Account = AccountClass(p.Credential, lookup)
		}
		out = append(out, p)
	}
	return out, nil
}

// SelectS32 returns the DH-S-32 rows of ids in S32Rows order, failing for an id that
// is not a DH-S-32 row. An empty ids selects every row of lane.
func SelectS32(lane string, ids []string) ([]AcceptanceRow, error) {
	var unknown []string
	for _, id := range ids {
		if _, ok := S32Row(id); !ok {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("not DH-S-32 rows: %s", strings.Join(unknown, ", "))
	}
	var out []AcceptanceRow
	for _, r := range S32Rows {
		if (len(ids) == 0 && r.Lane == lane) || slices.Contains(ids, r.ID) {
			out = append(out, r)
		}
	}
	return out, nil
}

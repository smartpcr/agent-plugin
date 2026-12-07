package acceptance

// s48ChatScenarios are the DH-S-48 scenarios of implementation-plan Stage 10.3
// (composer, chat and conversation): impl.md steps 48.6 to 48.10, and DH-E-JOBS-6,
// which the plan runs with 48.8 and impl.md lists under step 48.1 (zone rules on a
// machine with no zone database); its row keeps impl.md's step. Credentials are the
// acceptance index's (TestS48ScenariosAreUniqueAndIndexed). DH-E-UICHAT-1,
// DH-E-LEXICAL-1 and step (5) of DH-E-UICHAT-2 (the model picker, DH-ADR-39) name
// every engine, so they have a Safari half (MacOS, recorded NotRunMacOS) and a
// Firefox checklist item (S48Firefox). Every row runs the installed release
// candidate: its preflight is ServiceReleaseCandidate, as for Stage 10.4's rows.
var s48ChatScenarios = []S48Scenario{
	{ID: "DH-E-JOBS-6", Step: "48.1", Env: "E1, E7", Windows: true, Credential: CredentialNone, Extra: []Service{ServiceReleaseCandidate, ServiceCleanVM}},
	{ID: "DH-E-UICHAT-1", Step: "48.6", Env: "E1, E2, E5", Linux: true, Windows: true, MacOS: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-LEXICAL-1", Step: "48.6", Env: "E1, E2, E5", Linux: true, Windows: true, MacOS: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UICHAT-2", Step: "48.7", Env: "E1, E2, E5", Linux: true, Windows: true, MacOS: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UICHAT-3", Step: "48.7", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UICHAT-4", Step: "48.7", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UICONV-3", Step: "48.8", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UICONV-6", Step: "48.8", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-JOBS-5", Step: "48.8", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-BUNDLE-1", Step: "48.9", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-BUNDLE-2", Step: "48.9", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-VIEW-6", Step: "48.10", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-LLM-5", Step: "48.10", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate, ServiceLoggingProxy}},
}

// s48Firefox is what the manual Firefox checklist walks for a DH-S-48 scenario
// that names every engine (impl.md DH-S-48 "Manual checks": none count).
var s48Firefox = map[string]string{
	"DH-E-UICHAT-1":  "the composer island steps (1) to (8), (10) and (11): every module from the host, zero policy violations, one chip with the caret after it, removed whole and restored, plain paste in one undo step",
	"DH-E-LEXICAL-1": "a word composed with an input method (IME) and confirmed with Enter lands once in the draft and sends nothing; zero policy violations",
	"DH-E-UICHAT-2":  "step (5): the model picker opens by its control and by /model, searches and chooses another model, without an engine crash",
}

// S48Firefox is the Firefox checklist item of DH-S-48 scenario id, "" when it
// has no Firefox half.
func S48Firefox(id string) string { return s48Firefox[id] }

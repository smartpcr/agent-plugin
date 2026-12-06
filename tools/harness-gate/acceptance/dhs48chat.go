package acceptance

// s48ChatScenarios are the DH-S-48 scenarios of implementation-plan Stage 10.3
// (composer, chat and conversation): impl.md steps 48.6 to 48.10, and DH-E-JOBS-6,
// which the plan runs with 48.8 and impl.md lists under step 48.1 (zone rules on a
// machine with no zone database); its row keeps impl.md's step. Credentials are the
// acceptance index's (TestS48ScenariosAreUniqueAndIndexed). DH-E-UICHAT-1,
// DH-E-LEXICAL-1 and step (5) of DH-E-UICHAT-2 (the model picker, DH-ADR-39) name
// every engine, so they have a Firefox checklist item and a Safari half.
var s48ChatScenarios = []S48Scenario{
	{ID: "DH-E-JOBS-6", Step: "48.1", Windows: true, Credential: CredentialNone, Extra: []Service{ServiceCleanVM}},
	{ID: "DH-E-UICHAT-1", Step: "48.6", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Safari: true,
		Firefox: "the composer island steps (1) to (8), (10) and (11): every module from the host, zero policy violations, one chip with the caret after it, removed whole and restored, plain paste in one undo step"},
	{ID: "DH-E-LEXICAL-1", Step: "48.6", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Safari: true,
		Firefox: "a word composed with an input method (IME) and confirmed with Enter lands once in the draft and sends nothing; zero policy violations"},
	{ID: "DH-E-UICHAT-2", Step: "48.7", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Safari: true,
		Firefox: "step (5): the model picker opens by its control and by /model, searches and chooses another model, without an engine crash"},
	{ID: "DH-E-UICHAT-3", Step: "48.7", Linux: true, Windows: true, Credential: CredentialNone, Browser: true},
	{ID: "DH-E-UICHAT-4", Step: "48.7", Linux: true, Windows: true, Credential: CredentialNone, Browser: true},
	{ID: "DH-E-UICONV-3", Step: "48.8", Linux: true, Windows: true, Credential: CredentialNone, Browser: true},
	{ID: "DH-E-UICONV-6", Step: "48.8", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true},
	{ID: "DH-E-JOBS-5", Step: "48.8", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true},
	{ID: "DH-E-BUNDLE-1", Step: "48.9", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true},
	{ID: "DH-E-BUNDLE-2", Step: "48.9", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true},
	{ID: "DH-E-VIEW-6", Step: "48.10", Linux: true, Windows: true, Credential: CredentialNone, Browser: true},
	{ID: "DH-E-LLM-5", Step: "48.10", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceLoggingProxy}},
}

# DH-S-52 evidence

Closure status: open

Evidence record of [impl.md DH-S-52](../../../harness/impl.md#dh-s-52), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built, no scenario has run, and nothing below is a record of a run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 52.1 | DH-D-SUBAGENT-7 |  |  |
| 52.2 | DH-D-SUBAGENT-8 |  |  |
| 52.3 | DH-D-SDK-7 |  |  |
| 52.4 | DH-D-PYSDK-5 |  |  |
| 52.5 | DH-D-CONNECT-4 |  |  |
| 52.6 | DH-D-CONNECT-9 |  |  |
| 52.7 | DH-D-CONNECT-5 |  |  |
| 52.8 | DH-D-EXT-7 |  |  |
| 52.9 | DH-D-EXT-8 |  |  |
| 52.10 | DH-D-PTC-6 |  | Job form of `workflow` (C196; DH-ADR-29, INV-M5-8). Unit: `TestStoppedBackgroundJobRefusesItsToken` (SQLite home, `workflow.runs` folded from the reopened store; P-22), `TestKilledHostSettlesTheBackgroundWorkflowJob` (real `dsh` on a temp home: host killed and restarted, job settled `failed` cause `host-exit`, run `interrupted`, old token refused `tools/token-rejected` at the new host; P-22), `TestSettledBackgroundJobRevokesItsToken`, `TestBackgroundNestedCallKeepsTheHostingCallAsParent` (P-21), `TestOnlyWorkflowDeclaresTheJobForm`, `TestOnlyWorkflowDeclaresTheJobFormInTheComposedCatalogue` (INV-M5-8), `TestBackgroundRunOutputsNarrationAndMemberLines` (DH-T-PTC-13). Scenarios for 58.5: `TestBackgroundWorkflowObservedThenStopped` (DH-E-PTC-6), `TestPersonStopsSubagentJobAndWorkflow` (DH-E-UIWORK-2). Jobs-list check run 2026-12-09 by the agent in headless Chrome, `TestLaneStopsABackgroundWorkflowFromTheJobsList` (`internal/testkit/web`, tag `scenario`); see the register. |
| 52.11 | DH-D-BOOT-10 |  |  |
| 52.12 | DH-D-BUNDLE-10 |  |  |
| 52.13 | DH-D-UISET-7, DH-D-UIWORK-6 |  |  |
| 52.14 | DH-D-BOOT-10 |  |  |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-BOOT-5 | 52.14 | -- | guarded |  |  | pending |  |  |  |
| DH-E-EXT-3 | 52.14 | -- | guarded |  |  | pending |  |  |  |
| DH-E-CONNECT-3 | 52.14 | -- | guarded |  |  | pending |  |  |  |
| DH-E-UISET-5 | 52.14 | -- | guarded |  |  | pending |  |  |  |
| DH-E-CONNECT-2 | 58.4 | -- | later |  |  | pending |  |  |  |
| DH-E-CONNECT-4 | 58.4 | -- | later |  |  | pending |  |  |  |
| DH-E-PTC-6 | 58.5 | -- | later |  |  | pending |  |  |  |
| DH-E-UIWORK-2 | 58.5 | -- | later |  |  | pending |  |  |  |
| DH-E-PYSDK-4 | 58.6 | -- | later |  |  | pending |  |  |  |
| DH-E-SUBAGENT-4 | 58.7 | -- | later |  |  | pending |  |  |  |
| DH-E-SUBAGENT-5 | 58.7 | -- | later |  |  | pending |  |  |  |
| DH-E-ACPSDK-2 | 58.7 | -- | later |  |  | pending |  |  |  |
| DH-E-CLAUDEAGENTSDK-1 | 58.7 | -- | later |  |  | pending |  |  |  |
| DH-E-CODEX-1 | 58.7 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 52.10 | Stop a background workflow from the jobs list; a later call with its token is refused (DH-D-PTC-6, P-22). | Real `dsh web` (testhook build) on a temp home, Windows, Chrome headless: the model's `workflow` call with `run_in_background` started job `workflow-f734ebb6f1e02d0b`; its row in the session panel's Background jobs showed `running` with its narration; clicking the row's Stop turned it `killed`, reason "cancelled by the user", on the live stream with no reload; then `dsh tool call read` with the job's token at the still-running host printed `dsh tool call: tools/token-rejected: the call token is unknown or was revoked` and exited non-zero. No tripwire fired. Script ran with `defaultMode: danger-full-access` (pwsh cannot start under the restricted token, DH-E-SANDBOX-4). | agent (Copilot), automated via `TestLaneStopsABackgroundWorkflowFromTheJobsList`; no person has looked yet | `8c1117dc` + that test (committed with this row) | seen-by-agent |

## Security review outcome (implementation-plan P-37)

Forge's crew reviewed the P-37 files against P-37's five-item checklist. The last row naming P-37 and a full commit is the outcome in force. Under the operator's answer to `mcp-oauth-human-signoff`, this outcome is Stage 5.4's merge condition, and no human sign-off is required. The reviewed commit is #707's squash on `main`. Its P-37 files are byte-identical to #707's head `0d60d1d8`: `git diff --name-only` between the two commits over those files prints nothing.

The cited unit tests ran green on a checkout whose P-37 files are unchanged from the reviewed commit:

```
go -C src/harness test -race ./internal/connect/mcp/oauth/ ./internal/connect/mcp/ ./internal/connect/connector/... ./internal/archtest/ ./internal/ui/settings/
```

The e2e rows are those of `test/e2e/harness-DSH-M5/external_children_client_tools_connectors_and_authored_plugins_mcp_account_linking_and_connectors.feature`.

| Review | Reviewer | Reviewed commit | Files | Checklist |
| --- | --- | --- | --- | --- |
| P-37 | Forge QA crew (Stage 5.4 e2e generator, Copilot), 2026-12-14; first pass on #707's merged content | 0a529e9e21360a6b2236494830acca521d3cc5ee | `src/harness/internal/connect/mcp/oauth/oauth.go`, `oauth/link.go`, `connect/mcp/accounts.go`, `connect/mcp/connectors.go`, `connect/mcp/component.go`, `connect/mcp/bridge.go`, `connect/connector/connector.go`, `connector/hosted/hosted.go`, `connector/cliaccount/cliaccount.go`, `connector/cliaccount/component.go`, `connector/skillset/skillset.go`, `connector/skillset/component.go`, `internal/archtest/secrets.go` (its `internal/connect/mcp/oauth` entry) | (1) pass: tokens are written only through `Secrets.Set` under `<base>/gN/access` and `/refresh` (link.go:207-245 `save`). Log lines carry the server and reason only (link.go:105, 190, 301, 349, 362). Errors keep only an RFC 6749 error code and never quote a body (link.go:501, 539, 569 `oauthCode`). `OAuthConfig` (accounts.go:22) and `Account` (oauth.go:145) hold no token. The callback answer names a reason only (accounts.go:222). Shown by `TestTokenNeverInLogOrPage` and the e2e row "Token never in log or page" (session log and `ui/settings` connection cards). (2) pass: each `Link` draws a fresh 32-byte verifier and sends an S256 challenge (link.go:57, 79, 92). The state is single-use, matched in constant time and bounded by a deadline (link.go:141-150). A callback on another server's path or naming another issuer is refused (link.go:114-133). An attempt that an Unlink overtook is refused (link.go:172). Callback routes are only `/connect/mcp/<name>/callback` (oauth.go:267) on host.web, with the redirect origin taken from the host listener's `Origin()` (accounts.go:192-201, 239-262). Shown by `TestCallbackStateIsSingleUseAndBounded`, `TestCallbackOnAnotherServersPathIsRefused`, `TestUnlinkOvertakesCallback` and `TestLinkedAccountThroughTheHostListener`. (3) pass: `Reveal()` appears exactly at the three sites the `secrets.go` entry (secrets.go:33-40) names: `load` of the token-free grant record (link.go:263), `serverForm` (link.go:309, used only for the token endpoint at link.go:291 and the revocation endpoint at link.go:345), and `Transport`'s Authorization header (link.go:441), which runs only after the origin check (link.go:431). Shown by `TestRevealOnlyFromListedCallers`, `TestTokenOnlyToResourceOrigin` and `TestIssuerMustBeSecureAndNotRedirect`. (4) pass: `Unlink` sends one RFC 7009 revoke when the grant names a revocation endpoint (link.go:337-347). It then deletes the grant record (link.go:353) and every reference under the account's base (link.go:354-360). A revoke error is logged with its reason code only, and the local deletion still runs (link.go:348-351). Shown by `TestPKCELinkRefreshAndRevoke`, `TestFailedRevokeIsLoggedByReason`, `TestUnlinkWhileSharingIsOff` and the e2e row "PKCE link, refresh and revoke" (one revocation, no secret left). (5) pass: `cliaccount.Run` takes the registration's one-slot `op` before it runs, so a CLI's commands run one at a time (cliaccount.go:168-178). Each runs under `WithTimeoutCause` (cliaccount.go:192) and the `capped` stdout writer (cliaccount.go:194, 232-240; defaults at cliaccount.go:67). `skillset` refuses any source with a scheme as `connector/remote-skillset` (skillset.go:212-213). `readArchive` refuses an entry outside the one top-level directory, an unsafe path or a manifest overwrite (skillset.go:561-610). Shown by `TestOperationsAreSerializedPerRegistration`, `TestDeadlinesAndStdoutCap`, `TestSkillSetOnlyFromLocalDirectory`, `TestBadArchivesAreRefused` and the e2e row "Skill set only from a local directory". |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord

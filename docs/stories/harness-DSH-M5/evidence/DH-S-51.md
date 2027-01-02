# DH-S-51 evidence

Closure status: open

Evidence record of [impl.md DH-S-51](../../../harness/impl.md#dh-s-51), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built, no scenario has run, and nothing below is a record of a run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

Steps 51.4, 51.5 and 51.6 are withdrawn by DH-ADR-41 and owe no row: no build registers a sign-in flow, a callback route or an account credential kind (INV-M5-11). The M5-TC-14 catalogue golden, `internal/boot/builtin/testdata/catalogue.golden` (`TestCatalogueGolden`), renders the default build's `llm` family (the model routes; the whole default catalogue is pinned by `internal/boot/catalog/testdata/catalog.golden`) and the component each cloud tag adds. Every build, untagged or tagged, must match it, and the test fails on any component or service of any family named as a sign-in, callback or account credential, except `mcp.fleet.accounts`, which is named exactly as MCP server account linking (#707), not a model vendor's. The M5-TC-14 default-build golden, `tools/harness-gate/modcheck/testdata/default_cloud_modules.golden` (`TestDefaultBuildHasNoCloudModule`, INV-M5-6), holds only its header line: the untagged `go list -deps ./cmd/dsh` links no module that `modcheck.CloudVendorOf` gives a vendor. Each cloud route reads only a credential the platform's own chain already holds on the machine.

Lane evidence base (P-104): S9 f72d427dfcbf557948cc68531ac0fdf9a7703622, M 6c4959aa6ba62d0ec337b63ed64319d66a388f60, (m) 5b409f3c.
Lane evidence base (P-142): G a88ed931c09f34bb205ac58034ae8719fd13cf8d superseded (its iteration-20 raw test logs are gone), S43 7d3ca8e9e54f36bff8554a5e84fded687a26d28f.
Lane evidence base (P-163): S42 2aa2af6dbbb4272706ccd8e796bfeb8e1bc92c2f (#766); two-lane proof of Stage 4.2's integrated code, M5-TC-14 included (Stage 17.1 E 1).
Lane evidence base (P-184): S42 2aa2af6dbbb4272706ccd8e796bfeb8e1bc92c2f (#766); two-lane proof of Stage 4.2's integrated code, M5-TC-14 included, on the CoverageDebt repair 9e6183c79f713e53b26a59a2bd816bd3fca21596 (Stage 17.1 E 2).
Lane evidence base (P-189): S42 2aa2af6dbbb4272706ccd8e796bfeb8e1bc92c2f (#766); S21 1da516e67454bb4adff7c5e9969fa323d26c5fef (#885); two-lane proof of Stage 4.2's integrated code, M5-TC-14 included, after Stage 21.1's repairs (Stage 17.1 E 3).
## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 51.1 | DH-D-LLM-7 | 2aa2af6dbbb4272706ccd8e796bfeb8e1bc92c2f | Built on the branch, not merged: `internal/llm/provider/bedrock` under `dsh_bedrock`, component `llm.bedrock` (optional row under the tag only). Fake-tested: SigV4 turn against `cloudcred` with the STS web-identity exchange sent through a gate-permitted egress client (P-60 (b); `Observe` and `Handed` checked), an STS origin the gate does not list fails `sharing/origin-not-allowed` with zero requests, and an empty chain fails `llm/missing-credential` with zero requests. |
| 51.2 | DH-D-LLM-8 | 2aa2af6dbbb4272706ccd8e796bfeb8e1bc92c2f | Built on the branch, not merged: `internal/llm/provider/vertex` under `dsh_vertex` (Gemini and Messages drivers; project and location are inputs), component `llm.vertex`. The GCE metadata server source is not supported: only an application-default credentials file (`service_account` or `authorized_user`) is read, and its `token_uri` is reached through a gate-permitted egress client (P-60 (b)). Fake-tested: a `service_account` file's signed-JWT exchange and an `authorized_user` refresh at a loopback `token_uri`, each observed by egress with one `Handed` client for that origin; with no file and `GCE_METADATA_HOST` pointed at `cloudcred` the attempt fails `llm/missing-credential` naming the metadata source unsupported, with zero requests to `cloudcred` or egress; attempts that give up during a stalled refresh share one refresh, bounded by the chain's timeout. |
| 51.3 | DH-D-LLM-9 | 2aa2af6dbbb4272706ccd8e796bfeb8e1bc92c2f | Built on the branch, not merged: `internal/llm/provider/azureentra` under `dsh_azure` (Chat Completions and Responses drivers; non-interactive identities only, instance discovery disabled; `azure-cli` is refused before `az` runs, and every authority request goes through a gate-permitted egress client, P-60 (b)), component `llm.azure-entra`. The token is shared through the home's secrets directory and refreshed under the secret store's lock (`store.lock`). Fake-tested against `cloudcred`'s Entra authority: two launcher-started `dsh_azure` dsh processes on one temp home (`TestReleaseEntraRefreshOnceAcrossDshProcesses` in `internal/boot/builtin`), whose headless profile layer mounts `llm.azure-entra`, lists the authority under `sharing.kinds.model-request.origins` and trusts its CA through egress `extraCACerts`, with an expired shared token and the store lock held until both had started their turn, made one token request and sent the same bearer on both model requests; no identity fails `llm/missing-credential` with zero requests. |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md). `DH-E-LLM-7`, `-8` and `-9` are authored in `src/harness/internal/testkit/scenarios/llm_cloud_chain_scenario_test.go`, each with its TEC-3 preflight (`aws-account`, `gcp-project`, `azure-deployment`) and cleanup. `harness-gate require --stage DH-S-58` no longer names them. None has run: no credential is supplied (D-M5-3).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-LLM-7 | 58.1 | -- | later |  |  | pending |  |  |  |
| DH-E-LLM-8 | 58.1 | -- | later |  |  | pending |  |  |  |
| DH-E-LLM-9 | 58.1 | -- | later |  |  | pending |  |  |  |

## Manual checks register

Not performed: the manual check of steps 51.1, 51.2 and 51.3 (one turn per component, `llm.bedrock`, `llm.vertex` and `llm.azure-entra`, with real cloud credentials) is `open (credential policy)` under D-M5-3. No cloud account or credential is supplied, so nobody ran it and it has no row below. It is carried as an open ledger row with the `DH-D-LLM-7`, `-8` and `-9` rows of [enabling-table.md](enabling-table.md), which stay `disabled (open (credential policy), D-M5-3)`.

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Open items

- No person has made a manual check of this stage (impl.md sec. 1.3); a register row records what an agent saw. The checks owed are build blockers, listed under Story status (P-285) in README.md.

## ClosureRecord

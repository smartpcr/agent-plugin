# DH-S-32 evidence

Closure status: open

Evidence record of impl.md DH-S-32 for story `harness:DSH-M4` (implementation-plan Stage 5.1, core
acceptance preflight and credentials). DH-S-32 is an acceptance stage: its 17 scenario rows run only after
its entry holds, and no row has run yet.

**Kind.** Acceptance. Entry (M4-C-1, D-1; tech-spec section 3.1): DH-S-23..DH-S-31 built with their
guarded batches (23.14, 30.8) passed, and DH-S-17, DH-S-18 and DH-S-22 **closed**, each cited by the
closure commit of its `ClosureRecord` ("Closure status: closed at <sha>"). A prerequisite that is only
`built` refuses the run before any scenario starts.

## Entry confirmation

Checked with `harness-gate entry --story harness:DSH-M4 --stage DH-S-32 --scored`
(`closure.CheckStageEntryAt`; the closure commits are listed by `closure.ClosureCitations`).

| Prerequisite | Needed | State on this branch | Closure commit |
| --- | --- | --- | --- |
| DH-S-17 | closed | not closed (`docs/stories/harness-DSH-M2/evidence/DH-S-17.md` reads open) | none |
| DH-S-18 | closed | not closed (`docs/stories/harness-DSH-M2/evidence/DH-S-18.md` reads open) | none |
| DH-S-22 | closed (D-1) | no record (`docs/stories/harness-DSH-M3/evidence/DH-S-22.md`); open through step 22.12 | none |
| DH-S-23..DH-S-31 | built, 23.14 and 30.8 passed | see each stage's record | n/a |

The entry refuses the run: no DH-S-32 scenario may start, and this record stays open.

## Preflights

Run once per service before any scenario (`acceptance.PreflightRows`); a failed preflight records the
row `fail (preflight: <service>)`, never a skip.

| Service | Rows | Check |
| --- | --- | --- |
| `service:linux-wsl` | every `wsl` row | the WSL lane host |
| `service:model-route-claude-code` or `service:model-route-copilot` | `claude-session` / `copilot-session` rows | one tiny completion on the selected route |
| `service:chromium` | 32.6 (`DH-E-UICONV-5`), 32.10 (`DH-E-SUBAGENT-3`) | E5 Chrome for Testing |
| `service:owner-runtime-key` | `DH-E-LLM-2`, `DH-E-LLM-4`, `DH-E-CONTEXT-4`, `DH-E-UTIL-4` | D-3: `DSH_OWNER_RUNTIME_KEY` read only from the tester's shell; absent fails |

After the run, `acceptance.CheckSecrets` scans every DH-S-32 run record and log; a key, session token or
call token value (or a key-shaped string) fails the run naming the file and line, never the value
(M4-C-4, SP-11).

## Scenarios

| Scenario | Step | Lane | Credential | Result |
| --- | --- | --- | --- | --- |
| Every DH-S-32 row of `test/harness/acceptance-index.yaml` (`acceptance.S32Rows`) | 32.1..32.17 | wsl / win | none, claude-session, copilot-session, owner-runtime-key | not run (entry refused) |

## Evidence record (impl.md sec. 7.3)

### Exact tests and commands
- `go test ./acceptance/ ./closure/` in `tools/harness-gate` (`GOWORK=off`): ok.
- `go test -run 'TestM4|Entry' .` in `tools/harness-gate`: ok.
- `go vet` (default tags and `-tags=replay,scenario,bench`) on `./acceptance/ ./closure/`: exit 0.

### Open items
- The `harness-gate acceptance` runner subcommand and the `harness-scenarios.yml` DH-S-32 job are not built.
- No lane has run on an evidence commit.

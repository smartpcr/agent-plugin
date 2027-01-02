# DH-S-55 evidence

Closure status: open

Evidence record of [impl.md DH-S-55](../../../harness/impl.md#dh-s-55), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no scenario has run and no step is recorded as built; the only runs recorded below are the rows of the manual checks register. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 55.1 | DH-D-XHOOKS-1 | b4fd4c4aa418fdb69aa9da4a9e6f512d63c67b2f |  |
| 55.2 | DH-D-XHOOKS-2 | b4fd4c4aa418fdb69aa9da4a9e6f512d63c67b2f |  |
| 55.3 | DH-D-XHOOKS-3 | 3606c4b85e7c8c967308db86b55da46b7254f515 |  |
| 55.4 | DH-D-XHOOKS-4 | 54814d6fb84f0cfcdff1b403205a2339c6c1122f |  |
| 55.5 | DH-D-XHOOKS-5 | 54814d6fb84f0cfcdff1b403205a2339c6c1122f |  |
| 55.6 | DH-D-XHOOKS-6 | b8c4ec9d111ec0fb26c713c8ca15f4d016e31f4d |  |
| 55.7 | DH-D-XHOOKS-7 | b8c4ec9d111ec0fb26c713c8ca15f4d016e31f4d |  |
| 55.8 | DH-D-XHOOKS-8 | b005cb94bd8374d98c3aa9f337b7fd91f6a561d5 |  |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-OAR-1 | 58.8 | -- | later |  |  | pending |  |  |  |
| DH-E-XHOOKS-4 | 58.8 | -- | later |  |  | pending |  |  |  |
| DH-E-XHOOKS-1 | 58.12 | -- | later |  |  | pending |  |  |  |
| DH-E-XHOOKS-2 | 58.12 | -- | later |  |  | pending |  |  |  |
| DH-E-XHOOKS-3 | 58.13 | -- | later |  |  | pending |  |  |  |
| DH-E-XHOOKS-5 | 58.14 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 55.2 | `confine: none` applies to its own source only. Two claude-code sources with the same `PreToolUse` hook, which writes a file outside the workspace; only the second says `confine: none`. Linux (WSL2), bubblewrap: `go test ./internal/x/hooks/ -run TestConfinedHookCannotWriteOutsideTheWorkspace -v` | `held.json`: `hook/invoked` `"confine":"session"`, then `hook/result` `"decision":"none","exitCode":0,"stderrSummary":"stub-hook: touch: open .../held: read-only file system"`; no file outside. `free.json`: `hook/invoked` `"confine":"none"`, then `hook/result` `"decision":"none","exitCode":0`; its file outside exists | coding agent (automated run on a clean export of the commit, 2026-12-24 10:21 PST); no person has confirmed it | cde482e4 | manual |
| 55.5 | A wrong signature is refused before the body is parsed. A malformed JSON body (`{"ref": `) posted to the GitHub path of the ingress on loopback with a wrong and with a missing `X-Hub-Signature-256`, then with the right one: `go test ./internal/x/webhook -run TestWrongSignatureRefusedBeforeParse -count=1 -v` | `wrong signature, malformed JSON: 401 "the signature is not valid\n"` and the same for the missing one; the test also found no parse error in the host log and no delivery record. With the right signature the same body is parsed and refused 400 | coding agent (automated run on a clean export of the commit, Windows, 2026-12-24 17:27 PST); no person has confirmed it. The run used `-count=1`, against the standing rule to iterate on the test cache; the next row repeats it without | ea04cd2e | manual |
| 55.5 | The check of the row above on the revised implementation, without `-count=1`: `GOWORK=off go -C src/harness test -run TestWrongSignatureRefusedBeforeParse -v ./internal/x/webhook` | `wrong signature, malformed JSON: 401 "the signature is not valid\n"` and the same for the missing one; `--- PASS`, run and not `(cached)`, because the package had changed. The test's other assertions are those of the row above | coding agent (automated run, Windows, 2026-12-24 18:16 PST) in the working tree: the commit plus the iteration 3 changes of `x/webhook`, not committed yet when it ran; no person has confirmed it | a59b4946 | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Open items

- No person has made a manual check of this stage (impl.md sec. 1.3); a register row records what an agent saw. The checks owed are build blockers, listed under Story status (P-285) in README.md.

## ClosureRecord

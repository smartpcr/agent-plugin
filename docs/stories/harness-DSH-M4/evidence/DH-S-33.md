# DH-S-33 evidence

Closure status: open

Evidence record of impl.md DH-S-33 for story `harness:DSH-M4`. This file holds the **web part**
(implementation-plan Stage 6.2, steps 33.5 and 33.6). DH-S-33's other deliverables (MCP prompt
templates as commands, vendor command-line plugins) belong to other stages and record their own rows
here. DH-S-33 is **not** `built` until they do and the open items below close.

**Kind.** Build. Entry: Stage 6.1 (MCP client and server fleet) and the proxy and egress census stage.

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 33.5 | DH-D-CONNECT-6 (C132) | branch `ws/harness-DSH-M4/phase-connectors-plugins-credentials-and-operations-stage-web-access-and-egress-guard`, not merged | `connect/web` seam and registry (`web.service`, `web.Key`); `web/httpfetch` (`web.fetch.http`, per-origin `web-fetch` sharing permits); `web/tools` (`tool.web`: `web_search`, `web_fetch`, policy listener `tool.web/fetch`); a fetched PDF is saved through `storage.attachments` |
| 33.6 | DH-D-CONNECT-7 (C132) | same branch | `web/guard` classifier and policy; every hop re-checked; dialing only through `util/egress` (census lines for `web/guard`, `web/httpfetch`, `web/tools`) |

## Scenarios

| Scenario | Test | Proof | Result |
| --- | --- | --- | --- |
| Hostile redirect refused (TC-19) | `httpfetch.TestHostileRedirectRefused`, `webtools.TestWebFetchHostileRedirectRefused` | service:loopback-http | pass |
| Classifier table | `guard.TestClassifierTable` | in-process | pass |
| Same result shape across backends | `webtools.TestSearchResultShapeAcrossBackends` (`testdata/web/search-result.golden`) | golden | pass |

## Stage checks

| Check | Test | Result |
| --- | --- | --- |
| Network denied refuses with `web/network-denied`, nothing sent | `webtools.TestWebFetchNetworkDenied` | pass |
| Loopback or private destination asks on every call | `webtools.TestWebFetchPrivateAsksEveryCall`, `TestWebFetchPrivateRefusedSendsNothing` | pass |
| Composed components offer `web_fetch` and refuse without a sandbox policy | `webtools.TestComponentsOfferWebFetch` | pass |
| A refused Ask never authorizes a later call reusing its call id (DNS turned public) | `webtools.TestWebFetchRefusedCandidateNeverApproves` | pass |
| `allowDestinations` reaches the composed policy: exempt skips the Ask, non-exempt private asks, metadata forbidden | `webtools.TestComposedExemptionsSkipTheAsk` | pass |
| `fetchApproval: always` asks before every fetch (a refused public fetch sends nothing; metadata stays forbidden with no Ask); `never` is refused | `webtools.TestWebFetchApprovalAlways`, `TestComposedFetchApprovalAlways`, `TestConfigFetchApproval` | pass |
| Off-switch withdraws a web-fetch permit in flight | `httpfetch.TestGatePermitsHonourTheOffSwitch` | pass |

Command: `go -C src/harness test -race ./internal/connect/web/...`.

## Decisions

- **Mounting: optional (settled).** The operator answered `web-default-mount-ng7` with "Keep
  optional". No shipped layer mounts `web.service`, `web.fetch.http` or `tool.web`; they are
  `optional.yml` rows that a layer inserts. A default dsh therefore sends nothing (NG-7,
  `profile.Egress`), and the release's outbound set gains `web-fetch` only in a profile that mounts
  `web.fetch.http`. This is by design, not pending.

## Open items

- **Permit default (separate from mounting, unsettled).** Once `web.fetch.http` is mounted, the
  sharing gate decides whether a fetch to a given origin may send. Two operator answers conflict:
  `web-fetch-permit-source` says the per-origin `web-fetch` permit is on by default (what
  `host/sharing` implements today, `TestWebFetchPermitPerOrigin`), and
  `does-a-reviewer-approve-the-guard-s-address-clas` says it should be off by default, opt-in per
  origin. This waits on the operator (open question `web-fetch-permit-default`).
- `web_search` has no shipped search backend; only test providers register (plan step 35.4).

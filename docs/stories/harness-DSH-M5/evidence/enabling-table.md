# harness:DSH-M5 enabling table

The M5 enabling table (tech-spec sec. 2.3 and M5-W-9, architecture.md O-5), the counterpart of
[the M4 table](../../harness-DSH-M4/evidence/enabling-table.md). implementation-plan Stage 1.2 writes this
skeleton; Stage 11.7 fills it from the DH-S-58 and guarded records when DH-S-58 closes (C238). A feature is
enabled on a platform only where every one of its proving rows `passed` (impl.md sec. 1.4 rule 7,
tech-spec sec. 0.2); a `dropped`, `open (credential policy)` or `not run` row keeps it disabled with that
row as its reason (D-M5-5, M5-DOD-5). Eligible is not "on": experimental entries stay default-off and
senders stay off until the user opts in (M5-OPT-1, M5-OPT-2). Record format: [README.md](README.md).

`closure.ReadM5EnablingTable` reads this file, and `TestCommittedM5EnablingTable` holds the rows below:
each of M5-L-1..M5-L-6 once; each feature on Windows, Linux and macOS once; every macOS cell
`disabled (D-M5-2)`; the D-M5-3 rows `disabled (open (credential policy), D-M5-3)`; and the D-M5-6 rows
`disabled for public builds (D-M5-6)`.

## Lifted M4 restrictions (tech-spec sec. 2.3)

| ID | Restriction at M4 | Lifted by | Deliverables that become done | State | Reason |
|---|---|---|---|---|---|
| M5-L-1 | Vendor-account sign-in (`M4-DIS-1`) | None | None | withdrawn (DH-ADR-41) | There is no sign-in to enable |
| M5-L-2 | The host-status page's update path (`M4-DIS-2`) | `DH-E-WEBAPP-3` (50.9) | DH-D-WEBAPP-5 (and DH-D-WEBAPP-1, M5-I-3) | pending | No proving row recorded yet; the public update path stays disabled through M5 (D-M5-6) |
| M5-L-3 | Held-open P1 parts (`M4-DIS-3`) | Closing steps 50.8 (H-15, H-20) and 52.13 (H-16, H-17, H-18) | DH-D-HUMAN-10, DH-D-UISIDE-9, DH-D-UISET-7, DH-D-UIWORK-6 | pending | Closure records wait for DH-S-48 (D-M5-1) |
| M5-L-4 | P1 parts proven only together with P2 work (`M4-DIS-4`) | `DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HUMAN-5` (58.2); `DH-E-UIWORK-2` (58.5) | DH-D-HOST-4, -5, -6, DH-D-UISET-3, DH-D-HUMAN-10, DH-D-UIWORK-4, -6, -7 | pending | No proving row recorded yet; a `dropped` proving row keeps the deliverable disabled (D-M5-5) |
| M5-L-5 | P2 features not part of M4 (`M4-DIS-5`) | `DH-E-BOOT-5` (52.14); `DH-E-SUBAGENT-7` (54.7); `DH-E-ELECTRONUPDATER-2` (50.9) and `-1` (58.2) | DH-D-BOOT-10; DH-D-SUBAGENT-10; DH-D-CLI-8, DH-D-WEBAPP-10 | pending | No proving row recorded yet; `dsh update` stays disabled for public builds through M5 (D-M5-6) |
| M5-L-6 | P0 deliverables whose last scenario runs in S58 (impl.md sec. 10.4 S-1) | The S58 batch | DH-D-HOST-4, DH-D-HOST-8, DH-D-UISIDE-8 | pending | As M5-L-4 |

## Per feature and platform

One row per M5 feature (tech-spec sec. 2.1 capabilities, with the features fixed by D-M5-3 and D-M5-6
listed on their own) and platform. `pending` until Stage 11.7 records the feature's proving rows; it then
reads `enabled (<scenario ids>, DH-S-<n> record)` or `disabled (<row id>: <outcome>)`. macOS is fixed to
`disabled (D-M5-2)`. "G:" marks a guarded scenario run in its build stage. M5-CAP-14 (the known-limit
pages of DH-S-59) is published rows, not a feature, and is not listed.

| Feature | Built in | Proving rows (tech-spec sec. 2.1) | Platform | State | Reason |
|---|---|---|---|---|---|
| `M5-CAP-1` Framework pieces and small tools, except DH-D-CONNECT-11 | 49.1..49.11, 49.13..49.15 (DH-S-49) | `DH-E-CONTEXT-6`, `DH-E-MEDIA-6` (58.19) | Windows | pending | No proving row recorded yet |
| `M5-CAP-1` Framework pieces and small tools, except DH-D-CONNECT-11 | 49.1..49.11, 49.13..49.15 (DH-S-49) | `DH-E-CONTEXT-6`, `DH-E-MEDIA-6` (58.19) | Linux | pending | No proving row recorded yet |
| `M5-CAP-1` Framework pieces and small tools, except DH-D-CONNECT-11 | 49.1..49.11, 49.13..49.15 (DH-S-49) | `DH-E-CONTEXT-6`, `DH-E-MEDIA-6` (58.19) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `DH-D-CONNECT-11` Model-backed vendor search | 49.12 (DH-S-49) | `DH-E-CONNECT-8` (58.19) | Windows | disabled (open (credential policy), D-M5-3) | No cloud account or vendor key is supplied: `DH-E-CONNECT-8` is recorded `open (credential policy)` (M5-W-8) |
| `DH-D-CONNECT-11` Model-backed vendor search | 49.12 (DH-S-49) | `DH-E-CONNECT-8` (58.19) | Linux | disabled (open (credential policy), D-M5-3) | No cloud account or vendor key is supplied: `DH-E-CONNECT-8` is recorded `open (credential policy)` (M5-W-8) |
| `DH-D-CONNECT-11` Model-backed vendor search | 49.12 (DH-S-49) | `DH-E-CONNECT-8` (58.19) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `M5-CAP-2` Senders with consent, except the DH-D-STORE-9 contribution | 50.1..50.3, 50.8 (DH-S-50) | G: `DH-E-VIEW-4` (50.9); `DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HUMAN-5` (58.2); `DH-E-HOST-12` (58.18) | Windows | pending | No proving row recorded yet |
| `M5-CAP-2` Senders with consent, except the DH-D-STORE-9 contribution | 50.1..50.3, 50.8 (DH-S-50) | G: `DH-E-VIEW-4` (50.9); `DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HUMAN-5` (58.2); `DH-E-HOST-12` (58.18) | Linux | pending | No proving row recorded yet |
| `M5-CAP-2` Senders with consent, except the DH-D-STORE-9 contribution | 50.1..50.3, 50.8 (DH-S-50) | G: `DH-E-VIEW-4` (50.9); `DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HUMAN-5` (58.2); `DH-E-HOST-12` (58.18) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `DH-D-STORE-9` Session-log contribution | 50.4 (DH-S-50) | G: `DH-E-STORE-4` (50.9) | Windows | disabled (open (credential policy), D-M5-3) | No cloud account or vendor key is supplied: `DH-E-STORE-4` is recorded `open (credential policy)` (M5-W-8) |
| `DH-D-STORE-9` Session-log contribution | 50.4 (DH-S-50) | G: `DH-E-STORE-4` (50.9) | Linux | disabled (open (credential policy), D-M5-3) | No cloud account or vendor key is supplied: `DH-E-STORE-4` is recorded `open (credential policy)` (M5-W-8) |
| `DH-D-STORE-9` Session-log contribution | 50.4 (DH-S-50) | G: `DH-E-STORE-4` (50.9) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `M5-CAP-3` Upstream session importer | 50.5 (DH-S-50) | G: `DH-E-STORE-3` (50.9) | Windows | pending | No proving row recorded yet |
| `M5-CAP-3` Upstream session importer | 50.5 (DH-S-50) | G: `DH-E-STORE-3` (50.9) | Linux | pending | No proving row recorded yet |
| `M5-CAP-3` Upstream session importer | 50.5 (DH-S-50) | G: `DH-E-STORE-3` (50.9) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `DH-D-CLI-8` `dsh update` | 50.7 (DH-S-50) | G: `DH-E-ELECTRONUPDATER-2` (50.9); `DH-E-ELECTRONUPDATER-1` (58.2) | Windows | disabled for public builds (D-M5-6) | No production update key: public builds report "no update source" through M5, and a test-key pass never enables it (M5-OPT-12) |
| `DH-D-CLI-8` `dsh update` | 50.7 (DH-S-50) | G: `DH-E-ELECTRONUPDATER-2` (50.9); `DH-E-ELECTRONUPDATER-1` (58.2) | Linux | disabled for public builds (D-M5-6) | No production update key: public builds report "no update source" through M5, and a test-key pass never enables it (M5-OPT-12) |
| `DH-D-CLI-8` `dsh update` | 50.7 (DH-S-50) | G: `DH-E-ELECTRONUPDATER-2` (50.9); `DH-E-ELECTRONUPDATER-1` (58.2) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `DH-D-WEBAPP-10` The page's update notice | 50.7 (DH-S-50) | G: `DH-E-WEBAPP-3`, `DH-E-ELECTRONUPDATER-2` (50.9) | Windows | disabled for public builds (D-M5-6) | No production update key: public builds report "no update source" through M5, and a test-key pass never enables it (M5-OPT-12) |
| `DH-D-WEBAPP-10` The page's update notice | 50.7 (DH-S-50) | G: `DH-E-WEBAPP-3`, `DH-E-ELECTRONUPDATER-2` (50.9) | Linux | disabled for public builds (D-M5-6) | No production update key: public builds report "no update source" through M5, and a test-key pass never enables it (M5-OPT-12) |
| `DH-D-WEBAPP-10` The page's update notice | 50.7 (DH-S-50) | G: `DH-E-WEBAPP-3`, `DH-E-ELECTRONUPDATER-2` (50.9) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `M5-CAP-5` Workspace hand-off: "open in", host directory, taking a file out | 50.6, 50.8, 57.10 (DH-S-50, DH-S-57) | `DH-E-HOST-5`, `DH-E-UISIDE-4`, `DH-E-UICHAT-6` (58.3); `DH-E-HOST-10` (58.18) | Windows | pending | No proving row recorded yet |
| `M5-CAP-5` Workspace hand-off: "open in", host directory, taking a file out | 50.6, 50.8, 57.10 (DH-S-50, DH-S-57) | `DH-E-HOST-5`, `DH-E-UISIDE-4`, `DH-E-UICHAT-6` (58.3); `DH-E-HOST-10` (58.18) | Linux | pending | No proving row recorded yet |
| `M5-CAP-5` Workspace hand-off: "open in", host directory, taking a file out | 50.6, 50.8, 57.10 (DH-S-50, DH-S-57) | `DH-E-HOST-5`, `DH-E-UISIDE-4`, `DH-E-UICHAT-6` (58.3); `DH-E-HOST-10` (58.18) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `DH-D-LLM-7` Bedrock provider component (`llm.bedrock`) | 51.1 (DH-S-51) | `DH-E-LLM-7` (58.1) | Windows | disabled (open (credential policy), D-M5-3) | No cloud account or vendor key is supplied: `DH-E-LLM-7` is recorded `open (credential policy)` (M5-W-8), and the manual check of a real-credential turn is not performed ([DH-S-51.md](DH-S-51.md)) |
| `DH-D-LLM-7` Bedrock provider component (`llm.bedrock`) | 51.1 (DH-S-51) | `DH-E-LLM-7` (58.1) | Linux | disabled (open (credential policy), D-M5-3) | No cloud account or vendor key is supplied: `DH-E-LLM-7` is recorded `open (credential policy)` (M5-W-8), and the manual check of a real-credential turn is not performed ([DH-S-51.md](DH-S-51.md)) |
| `DH-D-LLM-7` Bedrock provider component (`llm.bedrock`) | 51.1 (DH-S-51) | `DH-E-LLM-7` (58.1) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `DH-D-LLM-8` Vertex provider component (`llm.vertex`) | 51.2 (DH-S-51) | `DH-E-LLM-8` (58.1) | Windows | disabled (open (credential policy), D-M5-3) | No cloud account or vendor key is supplied: `DH-E-LLM-8` is recorded `open (credential policy)` (M5-W-8), and the manual check of a real-credential turn is not performed ([DH-S-51.md](DH-S-51.md)) |
| `DH-D-LLM-8` Vertex provider component (`llm.vertex`) | 51.2 (DH-S-51) | `DH-E-LLM-8` (58.1) | Linux | disabled (open (credential policy), D-M5-3) | No cloud account or vendor key is supplied: `DH-E-LLM-8` is recorded `open (credential policy)` (M5-W-8), and the manual check of a real-credential turn is not performed ([DH-S-51.md](DH-S-51.md)) |
| `DH-D-LLM-8` Vertex provider component (`llm.vertex`) | 51.2 (DH-S-51) | `DH-E-LLM-8` (58.1) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `DH-D-LLM-9` Azure provider component (`llm.azure-entra`) | 51.3 (DH-S-51) | `DH-E-LLM-9` (58.1) | Windows | disabled (open (credential policy), D-M5-3) | No cloud account or vendor key is supplied: `DH-E-LLM-9` is recorded `open (credential policy)` (M5-W-8), and the manual check of a real-credential turn is not performed ([DH-S-51.md](DH-S-51.md)) |
| `DH-D-LLM-9` Azure provider component (`llm.azure-entra`) | 51.3 (DH-S-51) | `DH-E-LLM-9` (58.1) | Linux | disabled (open (credential policy), D-M5-3) | No cloud account or vendor key is supplied: `DH-E-LLM-9` is recorded `open (credential policy)` (M5-W-8), and the manual check of a real-credential turn is not performed ([DH-S-51.md](DH-S-51.md)) |
| `DH-D-LLM-9` Azure provider component (`llm.azure-entra`) | 51.3 (DH-S-51) | `DH-E-LLM-9` (58.1) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `M5-CAP-7` External runtimes and extension points | 52.1..52.13, 55.7 (DH-S-52, DH-S-55) | G: `DH-E-BOOT-5`, `DH-E-EXT-3`, `DH-E-CONNECT-3`, `DH-E-UISET-5` (52.14); `DH-E-CONNECT-2`, `-4` (58.4); `DH-E-PTC-6`, `DH-E-UIWORK-2` (58.5); `DH-E-PYSDK-4` (58.6); `DH-E-SUBAGENT-4`, `-5`, `DH-E-ACPSDK-2`, `DH-E-CLAUDEAGENTSDK-1`, `DH-E-CODEX-1` (58.7); `DH-E-OAR-1`, `DH-E-XHOOKS-4` (58.8) | Windows | pending | No proving row recorded yet |
| `M5-CAP-7` External runtimes and extension points | 52.1..52.13, 55.7 (DH-S-52, DH-S-55) | G: `DH-E-BOOT-5`, `DH-E-EXT-3`, `DH-E-CONNECT-3`, `DH-E-UISET-5` (52.14); `DH-E-CONNECT-2`, `-4` (58.4); `DH-E-PTC-6`, `DH-E-UIWORK-2` (58.5); `DH-E-PYSDK-4` (58.6); `DH-E-SUBAGENT-4`, `-5`, `DH-E-ACPSDK-2`, `DH-E-CLAUDEAGENTSDK-1`, `DH-E-CODEX-1` (58.7); `DH-E-OAR-1`, `DH-E-XHOOKS-4` (58.8) | Linux | pending | No proving row recorded yet |
| `M5-CAP-7` External runtimes and extension points | 52.1..52.13, 55.7 (DH-S-52, DH-S-55) | G: `DH-E-BOOT-5`, `DH-E-EXT-3`, `DH-E-CONNECT-3`, `DH-E-UISET-5` (52.14); `DH-E-CONNECT-2`, `-4` (58.4); `DH-E-PTC-6`, `DH-E-UIWORK-2` (58.5); `DH-E-PYSDK-4` (58.6); `DH-E-SUBAGENT-4`, `-5`, `DH-E-ACPSDK-2`, `DH-E-CLAUDEAGENTSDK-1`, `DH-E-CODEX-1` (58.7); `DH-E-OAR-1`, `DH-E-XHOOKS-4` (58.8) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `M5-CAP-8` Browser use, computer use, dictation | 53.1..53.7 (DH-S-53) | `DH-E-MEDIA-4`, `DH-E-XCUA-2`, `-3` (58.9); `DH-E-MEDIA-5`, `DH-E-XCUA-1` (58.10); `DH-E-XCUA-4` (58.11) | Windows | pending | No proving row recorded yet |
| `M5-CAP-8` Browser use, computer use, dictation | 53.1..53.7 (DH-S-53) | `DH-E-MEDIA-4`, `DH-E-XCUA-2`, `-3` (58.9); `DH-E-MEDIA-5`, `DH-E-XCUA-1` (58.10); `DH-E-XCUA-4` (58.11) | Linux | pending | No proving row recorded yet |
| `M5-CAP-8` Browser use, computer use, dictation | 53.1..53.7 (DH-S-53) | `DH-E-MEDIA-4`, `DH-E-XCUA-2`, `-3` (58.9); `DH-E-MEDIA-5`, `DH-E-XCUA-1` (58.10); `DH-E-XCUA-4` (58.11) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `M5-CAP-9` Worktrees, owned-only cleanup, change-request status, `isolation: worktree` | 54.1..54.6, 54.8 (DH-S-54) | G: `DH-E-XFORGE-1`, `-2`, `-3`, `-4`, `DH-E-SUBAGENT-7` (54.7) | Windows | pending | No proving row recorded yet |
| `M5-CAP-9` Worktrees, owned-only cleanup, change-request status, `isolation: worktree` | 54.1..54.6, 54.8 (DH-S-54) | G: `DH-E-XFORGE-1`, `-2`, `-3`, `-4`, `DH-E-SUBAGENT-7` (54.7) | Linux | pending | No proving row recorded yet |
| `M5-CAP-9` Worktrees, owned-only cleanup, change-request status, `isolation: worktree` | 54.1..54.6, 54.8 (DH-S-54) | G: `DH-E-XFORGE-1`, `-2`, `-3`, `-4`, `DH-E-SUBAGENT-7` (54.7) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `M5-CAP-10` Hooks, automatic review, webhooks, agent loops, agent terminals | 55.1..55.6, 55.8 (DH-S-55) | `DH-E-XHOOKS-1`, `-2` (58.12); `DH-E-XHOOKS-3` (58.13); `DH-E-XHOOKS-5` (58.14) | Windows | pending | No proving row recorded yet |
| `M5-CAP-10` Hooks, automatic review, webhooks, agent loops, agent terminals | 55.1..55.6, 55.8 (DH-S-55) | `DH-E-XHOOKS-1`, `-2` (58.12); `DH-E-XHOOKS-3` (58.13); `DH-E-XHOOKS-5` (58.14) | Linux | pending | No proving row recorded yet |
| `M5-CAP-10` Hooks, automatic review, webhooks, agent loops, agent terminals | 55.1..55.6, 55.8 (DH-S-55) | `DH-E-XHOOKS-1`, `-2` (58.12); `DH-E-XHOOKS-3` (58.13); `DH-E-XHOOKS-5` (58.14) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `M5-CAP-11` Inspector, profiles, event reader, work views, reports, recall, chat import | 56.1..56.9 (DH-S-56) | G: `DH-E-XINSPECT-4` (56.10); `DH-E-XINSPECT-1`, `-2`, `-3` (58.15) | Windows | pending | No proving row recorded yet |
| `M5-CAP-11` Inspector, profiles, event reader, work views, reports, recall, chat import | 56.1..56.9 (DH-S-56) | G: `DH-E-XINSPECT-4` (56.10); `DH-E-XINSPECT-1`, `-2`, `-3` (58.15) | Linux | pending | No proving row recorded yet |
| `M5-CAP-11` Inspector, profiles, event reader, work views, reports, recall, chat import | 56.1..56.9 (DH-S-56) | G: `DH-E-XINSPECT-4` (56.10); `DH-E-XINSPECT-1`, `-2`, `-3` (58.15) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `M5-CAP-12` Live sharing | 57.1..57.3 (DH-S-57) | `DH-E-XSHARE-1`, `-2` (58.16) | Windows | pending | No proving row recorded yet |
| `M5-CAP-12` Live sharing | 57.1..57.3 (DH-S-57) | `DH-E-XSHARE-1`, `-2` (58.16) | Linux | pending | No proving row recorded yet |
| `M5-CAP-12` Live sharing | 57.1..57.3 (DH-S-57) | `DH-E-XSHARE-1`, `-2` (58.16) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |
| `M5-CAP-13` Translation, titles, recommendations, remaining UI | 57.4..57.9, 57.11, 57.12 (DH-S-57) | `DH-E-XMISC-1` to `-4` (58.17) | Windows | pending | No proving row recorded yet |
| `M5-CAP-13` Translation, titles, recommendations, remaining UI | 57.4..57.9, 57.11, 57.12 (DH-S-57) | `DH-E-XMISC-1` to `-4` (58.17) | Linux | pending | No proving row recorded yet |
| `M5-CAP-13` Translation, titles, recommendations, remaining UI | 57.4..57.9, 57.11, 57.12 (DH-S-57) | `DH-E-XMISC-1` to `-4` (58.17) | macOS | disabled (D-M5-2) | macOS rows are `not run (macos-return-stage)` |

# DH-S-21 evidence (fixture: ready_s21)

Closure status: open

Entry evidence: `harness-gate ready --story harness:DSH-M3 --stage DH-S-20 --built` exited 0 (fixture).

Coverage: ui/render 91.2%, ui/chat 87.5%, ui/conversation 86.3%, ui/sidebar 88.0%, app/web 85.4%, testkit/web 86.9% (go test -cover; fixture)

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 21.1 | DH-D-UICONV-2 | 0a1b2c3 | sanitizer corpus (TC-11g) |
| 21.2 | DH-D-UICHAT-1 | 0a1b2c3 |  |
| 21.3 | DH-D-UICHAT-6 | 0a1b2c3 |  |
| 21.4 | DH-D-UICONV-1 | 0a1b2c3 | held open H-8 |
| 21.5 | DH-D-UICONV-3 | 0a1b2c3 |  |
| 21.6 | DH-D-UICONV-4 | 0a1b2c3 |  |
| 21.7 | DH-D-UICONV-6 | 0a1b2c3 |  |
| 21.8 | DH-D-UISIDE-1 | 0a1b2c3 |  |
| 21.9 | DH-D-UISIDE-8 | 0a1b2c3 |  |
| 21.10 | DH-D-WEBAPP-2 | 0a1b2c3 |  |
| 21.11 | DH-D-WEBAPP-1 | 0a1b2c3 |  |
| 21.12 | DH-D-WEBAPP-6 | 0a1b2c3 | browser-lane runs on ubuntu-latest and windows-latest (fixture) |
| 21.13 |  | 0a1b2c3 | guarded batch runs/DH-S-21-guarded-0a1b2c3.txt |

## Scenarios

| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-HUMAN-2 | Linux (WSL) | guarded | required | real-model | scratch home | 0a1b2c3 | passed | runs/DH-S-21-guarded-0a1b2c3.txt |
| DH-E-BOOT-2 | Linux (WSL) | guarded | required | no-model | scratch home | 0a1b2c3 | passed | runs/DH-S-21-guarded-0a1b2c3.txt |

Cleanup evidence: scratch home before the run empty; after cleanup empty (fixture).

### Authored here, run later

| Scenario | Runs in | Result |
| --- | --- | --- |
| DH-E-UICONV-2 | DH-S-48 | `not run` (authored, run later) |
| DH-E-UICONV-4 | DH-S-39 | `not run` (authored, run later) |
| DH-E-UICONV-5 | DH-S-32 | `not run` (authored, run later) |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 21.7 | against the real model: a prompt sent, one tool call approved, one rejected, a directory granted for the session, a reload mid-stream: what the page showed | seen as described | operator | 0a1b2c3 | `manual` |
| 21.1 | a script tag pasted as a prompt: it is inert | seen as described | operator | 0a1b2c3 | `manual` |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Open list

| Item | Closing step | State |
| --- | --- | --- |
| H-1 | 30.7 | open |
| H-2 | 23.13 | open |
| H-3 | 23.13 | open |
| H-4 | 30.7 | open |
| H-5 | 23.13 | open |
| H-6 | 25.8 | open |
| H-8 | 41.10 | open |
| H-9 | 34.8 | open |
| H-10 | 29.7 | open |
| H-11 | 36.5 | open |
| H-12 | 34.8 | open |

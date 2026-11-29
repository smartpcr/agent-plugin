# DH-S-19 evidence (fixture: real_model_replay)

Closure status: open

Coverage: 85.0% of every touched package (go test -cover; fixture)

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 19.1 |  | 0a1b2c3 |  |
| 19.2 |  | 0a1b2c3 |  |
| 19.3 |  | 0a1b2c3 |  |
| 19.4 |  | 0a1b2c3 |  |
| 19.5 |  | 0a1b2c3 |  |
| 19.6 |  | 0a1b2c3 |  |
| 19.7 |  | 0a1b2c3 |  |

## Scenarios

| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-STORAGE-1 | Linux (WSL) | guarded | required | real-model | scratch home | 0a1b2c3 | passed | run-dh-e-storage-1.txt |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 19.3 | the event stream opened with a valid cookie, the connection dropped and resumed with the last event id: no event missing or repeated | seen as described | operator | 0a1b2c3 | `manual` |
| 19.2 | a state-changing request without the form token: the refusal | seen as described | operator | 0a1b2c3 | `manual` |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |
| The six continuation failure codes | impl.md sec. 9.1; m3-unconfirmed-defaults | confirmed as is | owner | 0a1b2c3 |

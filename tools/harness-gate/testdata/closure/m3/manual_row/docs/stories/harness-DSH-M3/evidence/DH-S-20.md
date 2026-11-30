# DH-S-20 evidence (fixture: manual_row)

Closure status: open

Entry evidence: `harness-gate entry --story harness:DSH-M3` exited 0 and `harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built` exited 0 (fixture).

Coverage: ui/shell 88.1%, ui/kit 90.4%, ui/gallery 86.0%, host/inventory 85.2% (go test -cover; fixture)

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 20.1 | DH-D-UICORE-7 | 0a1b2c3 |  |
| 20.2 | DH-D-UICORE-1 | 0a1b2c3 |  |
| 20.3 | DH-D-UICORE-3 | 0a1b2c3 |  |
| 20.4 | DH-D-UICORE-4 | 0a1b2c3 |  |
| 20.5 | DH-D-HOST-10 | 0a1b2c3 | held open H-9 |
| 20.6 | DH-D-UICORE-2 | 0a1b2c3 |  |
| 20.7 | DH-D-UICORE-5 | 0a1b2c3 |  |
| 20.8 | DH-D-UICORE-6 | 0a1b2c3 |  |
| 20.9 | DH-D-UIKIT-1 | 0a1b2c3 |  |
| 20.10 | DH-D-UIKIT-2 | 0a1b2c3 |  |
| 20.11 | DH-D-UIKIT-3 | 0a1b2c3 | held open H-22 |
| 20.12 | DH-D-UIKIT-4 | 0a1b2c3 |  |
| 20.13 | DH-D-UIKIT-5 | 0a1b2c3 |  |
| 20.14 | DH-D-UIKIT-9 | 0a1b2c3 |  |
| 20.15 | DH-D-UIKIT-10 | 0a1b2c3 | gallery goldens; single-CSP-writer check |

## Scenarios

| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 20.15 | the gallery in a Chromium-family browser, Firefox and Safari: each widget by keyboard alone, language and scheme switched, what was seen per browser | seen as described per browser below | operator | 0a1b2c3 | `manual` |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |
| On-screen name `dsh` with a neutral mark | impl.md sec. 9.1; m3-unconfirmed-defaults | confirmed as is | owner | 0a1b2c3 |
| Phones best effort | impl.md sec. 9.1; m3-unconfirmed-defaults | confirmed as is | owner | 0a1b2c3 |
| F-5 import-map hash sources | impl.md sec. 9.1; m3-unconfirmed-defaults | confirmed as is | owner | 0a1b2c3 |

### Manual checks

| Browser | Version | Label | Seen |
| --- | --- | --- | --- |
| Chromium (Chrome for Testing via `DSH_BROWSER`) | 131.0.6778.85 | `manual` | every widget operated by keyboard alone in en, zh, light and dark |
| Firefox | 133.0 | `manual` | the written checklist walked |
| Safari |  | `not run` | no macOS machine (macos-return-stage) |

### Open items

| Item | Step | State |
| --- | --- | --- |
| H-9 | 20.5 | open until step 34.8 |
| H-22 | 20.11 | open until step 43.2 |

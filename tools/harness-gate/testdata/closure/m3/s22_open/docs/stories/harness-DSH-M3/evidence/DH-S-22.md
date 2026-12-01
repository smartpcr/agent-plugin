# DH-S-22 evidence (fixture: s22_open)

Closure status: open

Entry evidence: `harness-gate entry --story harness:DSH-M3` exited 0 (fixture; the live record pastes its output and commit SHA here).

Steps 22.1 to 22.11 ran and their rows passed; step 22.12 stays open (M3-C-7): its Firefox legs are a manual walk, never passed, and its Safari legs are not run (no macOS machine). DH-E-UICONV-1 stays open with it (M3-DEC-4).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 22.1 |  | 0a1b2c3 | run; rows passed |
| 22.2 |  | 0a1b2c3 | run; rows passed |
| 22.3 |  | 0a1b2c3 | run; rows passed |
| 22.4 |  | 0a1b2c3 | run; rows passed |
| 22.5 |  | 0a1b2c3 | run; rows passed |
| 22.6 |  | 0a1b2c3 | run; rows passed |
| 22.7 |  | 0a1b2c3 | run; rows passed |
| 22.8 |  | 0a1b2c3 | run; rows passed |
| 22.9 |  | 0a1b2c3 | run; rows passed |
| 22.10 |  | 0a1b2c3 | run; rows passed |
| 22.11 |  | 0a1b2c3 | run; rows passed |
| 22.12 |  |  | open: Firefox walked manually (M3-C-7), Safari not run (macos-return-stage) |

## Scenarios

| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-WEBAPP-5 | Linux | acceptance | required | replay | ubuntu-latest hosted runner; Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-WEBAPP-5-Linux-0a1b2c3.txt |
| DH-E-WEBAPP-5 | Windows | acceptance | required | replay | windows-latest hosted runner; Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-WEBAPP-5-Windows-0a1b2c3.txt |
| DH-E-HOST-1 | chromium | acceptance | required | no-model | windows/amd64; Chromium 138.0.7204.49; Edge 138.0.3351.55 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-HOST-1-chromium-0a1b2c3.txt |
| DH-E-HOST-2 | chromium | acceptance | required | no-model | windows/amd64 to linux/amd64 (E5); Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-HOST-2-chromium-0a1b2c3.txt |
| DH-E-API-2 | chromium | acceptance | required | no-model | windows/amd64 to linux/amd64 (E5); Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-API-2-chromium-0a1b2c3.txt |
| DH-E-BOOT-1 | Windows 11 | acceptance | required | no-model | windows/amd64 (Windows 11 24H2) | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-BOOT-1-Windows-11-0a1b2c3.txt |
| DH-E-BOOT-1 | Linux | acceptance | required | no-model | linux/amd64 (WSL) | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-BOOT-1-Linux-0a1b2c3.txt |
| DH-E-API-1 | chromium | acceptance | required | replay | windows/amd64; Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-API-1-chromium-0a1b2c3.txt |
| DH-E-GOUISTACK-1 | chromium | acceptance | required | replay | windows/amd64; Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-GOUISTACK-1-chromium-0a1b2c3.txt |
| DH-E-GOUISTACK-2 | chromium | acceptance | required | replay | windows/amd64; Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-GOUISTACK-2-chromium-0a1b2c3.txt |
| DH-E-UICORE-1 | chromium | acceptance | required | replay | windows/amd64; Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-UICORE-1-chromium-0a1b2c3.txt |
| DH-E-UICORE-2 | chromium | acceptance | required | replay | windows/amd64; Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-UICORE-2-chromium-0a1b2c3.txt |
| DH-E-UICORE-3 | chromium | acceptance | required | replay | windows/amd64; Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-UICORE-3-chromium-0a1b2c3.txt |
| DH-E-UIKIT-1 | chromium | acceptance | required | replay | windows/amd64; Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-UIKIT-1-chromium-0a1b2c3.txt |
| DH-E-UIKIT-2 | chromium | acceptance | required | replay | windows/amd64; Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-UIKIT-2-chromium-0a1b2c3.txt |
| DH-E-UICONV-1 | chromium | acceptance | required | replay | windows/amd64; Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-UICONV-1-chromium-0a1b2c3.txt |
| DH-E-UICHAT-5 | chromium | acceptance | required | replay | windows/amd64; Chromium 138.0.7204.49 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-UICHAT-5-chromium-0a1b2c3.txt |
| DH-E-HUMAN-1 | chromium | acceptance | required | real-model | windows/amd64; Chromium 138.0.7204.49; claude-sonnet-4-5 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-HUMAN-1-chromium-0a1b2c3.txt |
| DH-E-HUMAN-6 | chromium | acceptance | required | real-model | windows/amd64; Chromium 138.0.7204.49; claude-sonnet-4-5 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-HUMAN-6-chromium-0a1b2c3.txt |
| DH-E-HUMAN-7 | chromium | acceptance | required | real-model | windows/amd64; Chromium 138.0.7204.49; claude-sonnet-4-5 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-HUMAN-7-chromium-0a1b2c3.txt |
| DH-E-BUNDLE-3 | chromium | acceptance | required | real-model | windows/amd64; Chromium 138.0.7204.49; claude-sonnet-4-5 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-BUNDLE-3-chromium-0a1b2c3.txt |
| DH-E-UIKIT-5 | firefox | acceptance | required | no-model | windows/amd64 | 0a1b2c3 | manual (Firefox 140.0.2; 9 items: 8 pass, 1 differ) | evidence/runs/DH-S-22-DH-E-UIKIT-5-firefox-0a1b2c3.txt |
| DH-E-UICONV-1 | firefox | acceptance | required | replay | windows/amd64 | 0a1b2c3 | manual (Firefox 140.0.2; 9 items: 8 pass, 1 differ) | evidence/runs/DH-S-22-DH-E-UICONV-1-firefox-0a1b2c3.txt |
| DH-E-API-1 | firefox | acceptance | required | replay | windows/amd64 | 0a1b2c3 | manual (Firefox 140.0.2; 9 items: 8 pass, 1 differ) | evidence/runs/DH-S-22-DH-E-API-1-firefox-0a1b2c3.txt |
| DH-E-GOUISTACK-1 | firefox | acceptance | required | replay | windows/amd64 | 0a1b2c3 | manual (Firefox 140.0.2; 9 items: 8 pass, 1 differ) | evidence/runs/DH-S-22-DH-E-GOUISTACK-1-firefox-0a1b2c3.txt |
| DH-E-GOUISTACK-2 | firefox | acceptance | required | replay | windows/amd64 | 0a1b2c3 | manual (Firefox 140.0.2; 9 items: 8 pass, 1 differ) | evidence/runs/DH-S-22-DH-E-GOUISTACK-2-firefox-0a1b2c3.txt |
| DH-E-UICORE-2 | firefox | acceptance | required | replay | windows/amd64 | 0a1b2c3 | manual (Firefox 140.0.2; 9 items: 8 pass, 1 differ) | evidence/runs/DH-S-22-DH-E-UICORE-2-firefox-0a1b2c3.txt |
| DH-E-UICORE-3 | firefox | acceptance | required | replay | windows/amd64 | 0a1b2c3 | manual (Firefox 140.0.2; 9 items: 8 pass, 1 differ) | evidence/runs/DH-S-22-DH-E-UICORE-3-firefox-0a1b2c3.txt |
| DH-E-UIKIT-5 | safari | acceptance | required | no-model | windows/amd64 | 0a1b2c3 | not run (macos-return-stage) | evidence/runs/DH-S-22-DH-E-UIKIT-5-safari-0a1b2c3.txt |
| DH-E-UICONV-1 | safari | acceptance | required | replay | windows/amd64 | 0a1b2c3 | not run (macos-return-stage) | evidence/runs/DH-S-22-DH-E-UICONV-1-safari-0a1b2c3.txt |
| DH-E-API-1 | safari | acceptance | required | replay | windows/amd64 | 0a1b2c3 | not run (macos-return-stage) | evidence/runs/DH-S-22-DH-E-API-1-safari-0a1b2c3.txt |
| DH-E-GOUISTACK-1 | safari | acceptance | required | replay | windows/amd64 | 0a1b2c3 | not run (macos-return-stage) | evidence/runs/DH-S-22-DH-E-GOUISTACK-1-safari-0a1b2c3.txt |
| DH-E-GOUISTACK-2 | safari | acceptance | required | replay | windows/amd64 | 0a1b2c3 | not run (macos-return-stage) | evidence/runs/DH-S-22-DH-E-GOUISTACK-2-safari-0a1b2c3.txt |
| DH-E-UICORE-2 | safari | acceptance | required | replay | windows/amd64 | 0a1b2c3 | not run (macos-return-stage) | evidence/runs/DH-S-22-DH-E-UICORE-2-safari-0a1b2c3.txt |
| DH-E-UICORE-3 | safari | acceptance | required | replay | windows/amd64 | 0a1b2c3 | not run (macos-return-stage) | evidence/runs/DH-S-22-DH-E-UICORE-3-safari-0a1b2c3.txt |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

### Source and build identity

Commit 0a1b2c3 (fixture).

### Environment and fixture

Browsers: Chromium 138.0.7204.49 (22.1 to 22.11), Firefox 140.0.2 (22.12, manual walk); Safari not available (macos-return-stage). Model: claude-sonnet-4-5 on the signed-in Claude Code route for the real-model rows (DH-E-HUMAN-1, DH-E-HUMAN-6, DH-E-HUMAN-7, DH-E-BUNDLE-3).

### Exact tests and commands

`harness-gate ready --story harness:DSH-M3 --stage DH-S-22` (fixture).

### Run identifiers

One run file per row under evidence/runs/ (fixture).

### Results

22.1 to 22.11 passed; 22.12 open.

### Manual checks

The 22.12 Firefox walk: 9 items, 8 pass, 1 differ.

### Cleanup evidence

Scratch homes removed after each run (fixture).

### Open items

Held open: step 22.12 (Firefox recorded manual, M3-C-7; Safari not run, macos-return-stage) and DH-E-UICONV-1 (M3-DEC-4: open until Chromium, Firefox and Safari ran it).

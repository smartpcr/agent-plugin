# DH-S-32 evidence (golden fixture)

Closure status: closed at 0123abcd

Fixture of `closure.S32Ready`: the DH-S-32 ClosureRecord with all 17 required rows `pass` and the macOS
half of DH-E-UTIL-4 excluded (D-2). Not a record of any run.

## ClosureRecord

| Scenario | Step | OS | Credential | Run id | Commit | Result |
| --- | --- | --- | --- | --- | --- | --- |
| DH-E-LLM-2 | 32.1 | Linux (WSL) | owner-runtime-key | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-LLM-4 | 32.1 | Linux (WSL) | owner-runtime-key | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-VIEW-3 | 32.2 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-CONTEXT-1 | 32.3 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-CONTEXT-3 | 32.3 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-CONTEXT-4 | 32.3 | Linux (WSL) | owner-runtime-key | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-UTIL-4 | 32.3 | Windows | owner-runtime-key | `s32-win-0123abcd` | 0123abcd | pass |
| DH-E-UTIL-4 | 32.3 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-CONTEXT-5 | 32.4 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-PTC-5 | 32.5 | Linux (WSL) | copilot-session | `s32-wsl-cop-0123abcd` | 0123abcd | pass |
| DH-E-UICONV-5 | 32.6 | Linux (WSL) | none | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-JOBS-3 | 32.7 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-JOBS-4 | 32.8 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-SUBAGENT-1 | 32.9 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-SUBAGENT-2 | 32.9 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-SUBAGENT-6 | 32.9 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-SUBAGENT-3 | 32.10 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |
| DH-E-PTC-1 | 32.11 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |

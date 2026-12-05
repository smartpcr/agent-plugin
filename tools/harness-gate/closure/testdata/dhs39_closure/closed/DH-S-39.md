# DH-S-39 evidence (golden fixture)

Closure status: closed at 0123abcd

Fixture of `closure.S39Ready`: the DH-S-39 ClosureRecord with every required row `pass` (the Linux and
Windows halves of `acceptance.S39Scenarios`) and the macOS rows excluded (D-2). Not a record of any run.

## ClosureRecord

| Scenario | Step | OS | Credential | Run id | Commit | Result |
| --- | --- | --- | --- | --- | --- | --- |
| DH-E-UTIL-2 | 39.1 | Linux (WSL) | claude-session | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-SANDBOX-2 | 39.2 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-SANDBOX-3 | 39.2 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-HOST-11 | 39.2 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-HOST-11 | 39.2 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-SANDBOX-5 | 39.3 | Linux (WSL) | claude-session | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-SANDBOX-5 | 39.3 | Windows | claude-session | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-EXEC-8 | 39.3 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-EXEC-8 | 39.3 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-HOST-7 | 39.4 | Linux (WSL) | claude-session | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-HOST-8 | 39.4 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-HOST-9 | 39.4 | Windows | claude-session | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-EXEC-2 | 39.5 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-EXEC-3 | 39.5 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-EXEC-7 | 39.5 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-EXEC-4 | 39.6 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-EXEC-5 | 39.6 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-EXEC-6 | 39.6 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-TOOLS-2 | 39.7 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-TOOLS-2 | 39.7 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-TOOLS-3 | 39.7 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-TOOLS-3 | 39.7 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-TOOLS-4 | 39.7 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-TOOLS-4 | 39.7 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-CLI-3 | 39.7 | Linux (WSL) | claude-session | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-CLI-3 | 39.7 | Windows | claude-session | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-STORAGE-3 | 39.8 | Linux (WSL) | owner-runtime-key | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-STORAGE-3 | 39.8 | Windows | owner-runtime-key | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-JOBS-1 | 39.9 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-JOBS-1 | 39.9 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-PTC-2 | 39.10 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-PTC-2 | 39.10 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-PTC-3 | 39.10 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-PTC-3 | 39.10 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-PTC-4 | 39.10 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-PTC-4 | 39.10 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-UICONV-4 | 39.11 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-UICONV-4 | 39.11 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-SDK-2 | 39.12 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-SDK-2 | 39.12 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-BOOT-4 | 39.13 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-BOOT-4 | 39.13 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-BUNDLE-5 | 39.14 | Linux (WSL) | owner-runtime-key | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-BUNDLE-5 | 39.14 | Windows | owner-runtime-key | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-UTIL-1 | 39.15 | Linux (WSL) | owner-runtime-key | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-UTIL-1 | 39.15 | Windows | owner-runtime-key | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-CONNECT-1 | 39.16 | Linux (WSL) | claude-session | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-CONNECT-1 | 39.16 | Windows | claude-session | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-CONNECT-5 | 39.16 | Linux (WSL) | claude-session | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-CONNECT-5 | 39.16 | Windows | claude-session | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-CONNECT-6 | 39.16 | Linux (WSL) | owner-runtime-key | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-CONNECT-6 | 39.16 | Windows | owner-runtime-key | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-CONNECT-7 | 39.16 | Linux (WSL) | claude-session | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-CONNECT-7 | 39.16 | Windows | claude-session | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-EXT-1 | 39.17 | Linux (WSL) | claude-session | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-EXT-1 | 39.17 | Windows | claude-session | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-EXT-2 | 39.17 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-EXT-2 | 39.17 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-EXT-4 | 39.17 | Linux (WSL) | claude-session | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-EXT-4 | 39.17 | Windows | claude-session | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-MEDIA-1 | 39.18 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-MEDIA-2 | 39.18 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-MEDIA-2 | 39.18 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-MEDIA-3 | 39.18 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-MEDIA-3 | 39.18 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-SDK-3 | 39.19 | Linux (WSL) | owner-runtime-key | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-SDK-3 | 39.19 | Windows | owner-runtime-key | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-ACPSDK-1 | 39.19 | Linux (WSL) | owner-runtime-key | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-ACPSDK-1 | 39.19 | Windows | owner-runtime-key | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-PYSDK-1 | 39.20 | Linux (WSL) | owner-runtime-key | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-PYSDK-1 | 39.20 | Windows | owner-runtime-key | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-PYSDK-2 | 39.20 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-PYSDK-2 | 39.20 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |
| DH-E-PYSDK-3 | 39.20 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |
| DH-E-PYSDK-3 | 39.20 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |

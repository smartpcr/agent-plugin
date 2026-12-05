# DH-S-43 evidence

Closure status: open

This is the evidence record of impl.md DH-S-43 for story `harness:DSH-M4`. It holds **Stage 8.8** of the
implementation plan:
- 43.5, adding a plugin from a local directory;
- 43.6, connections;
- 43.7, permissions;
- 43.8, skills;
- 43.9, the guarded batch of DH-E-UISET-1, DH-E-STORAGE-5, DH-E-UISET-4 and DH-E-UISET-3.

The work is on branch `ws/harness-DSH-M4/phase-browser-ui-at-parity-stage-plugin-connection-permission-and-skill-pages`,
which is not merged.

DH-S-43 is **not** `built`, and `test/harness/acceptance-index.yaml` keeps it `open`. It is still missing:
- the plugin page's lifecycle after install: re-approve, restart, remove, the source-changed banner and live status
  (DH-E-UISET-4 needs them), and credential-reference choices for a requested `credential.use`;
- web provider selection on the connections page;
- a `dsh web` plus stub-plugin process proof of the add flow;
- browser drivers for the four batch scenarios: no `//dsh:scenario` binding for them exists yet, so the batch
  starts no scenario;
- the guarded run itself. By the operator's decision, the operator runs it on a machine with pinned Chrome
  (`DSH_BROWSER`) and a signed-in route (DH-E-UISET-4 needs `claude-session`) after the batch lands;
- gate lane runs on the evidence commit;
- reviewer approval. The approval-, grant- and permission-sensitive files wait for human review on the pull request.

H-16 and H-17 stay open: account linking and connectors have no control and no route (INV-14).

## Steps

| Step | Deliverable | State |
| --- | --- | --- |
| 43.5 | `internal/ui/settings/plugins.go`: section Plugins, routes `plugin.inspect` (`POST /plugins/inspect`) and `plugin.add` (`POST /plugins`), both the owner's; the requested capabilities are listed unticked; the add re-inspects and refuses a changed digest or an unrequested grant; nothing runs before approval | built; open: lifecycle, source change, live status, credential mapping |
| 43.6 | `internal/ui/settings/connections.go`: MCP server health and each web provider's availability, read-only; no account-linking or connector control or route (`settings-routes.golden`) | built; open: provider selection |
| 43.7 | `internal/ui/settings/permissions.go`: section Permissions. The new-session preset is the live setting `permission.presets` `config.defaultPreset` (now `dsh:"live"`), edited through `PUT /api/settings/user`, offering every preset but `auto`; the config check still refuses `auto`, `custom` and unknown names. Each running session has a switch over every preset (route `permission.set`, `POST /settings/permissions/{sid}`, the owner's, attributed to channel `ui`), which ends that session's grants and leaves the default | built |
| 43.8 | `internal/ui/settings/skills.go`: section Skills. For each running session, the skills its folder resolves to through `context/skill`, each with class and provider; then shadowed (by which class), disabled and refused definitions; then each source's state | built (read-only; a per-skill switch is open) |
| 43.9 | batch `43.9` in `tools/harness-gate/guarded/batch.go` (`TestBatchOfDHS43`), Windows lane, "scratch homes, pinned Chrome and a signed-in route" | partly built: registration only; drivers and run open |

## Checks run

| Check | Command | Result |
| --- | --- | --- |
| Settings sections, routes and goldens (plugins, connections, permissions, skills, nav, route list) | `go -C src/harness test ./internal/ui/settings/` | passed |
| Session switch ends grants and leaves the default; default edit leaves the session; auto/custom/unknown refused; guest refused | `go -C src/harness test ./internal/ui/settings/ -run 'TestPermissions\|TestSessionSwitch'` | passed |
| Skills per session with source and why unusable | `go -C src/harness test ./internal/ui/settings/ -run TestSkills` | passed |
| Catalogue keys, permission config, settings form, skill registry | `go -C src/harness test ./internal/ui/msg/ ./internal/human/permission/ ./internal/storage/settings/ ./internal/context/skill/ ./internal/host/routes/settings/` | passed |
| Batch registration | `GOWORK=off go -C tools/harness-gate test ./guarded/ -run '^TestBatchOfDHS4'` | passed |

Failures that also occur on HEAD (checked on a `git archive HEAD` export), so they say nothing about this stage:
`boot` `TestFiveProfilesRunAsProcessesAndExitCleanly/sdk`, `boot/builtin` `TestReleaseStorage6Seed`, `boot/catalog`
`TestSourceRules`, `boot/launch` `TestEnvPrecedence` and `TestSystemProxyFrozenAsLaunchSource`, `boot/profile`
`TestBuiltinProfilesCompose`, `guarded` `TestBatchACLRoots`.

## Scenarios

| Scenario | Venue | Result |
| --- | --- | --- |
| DH-E-UISET-1 (a live setting from two browsers and a second process) | operator, pinned Chrome | not run; no driver |
| DH-E-STORAGE-5 | operator, pinned Chrome | not run; no driver |
| DH-E-UISET-4 (plugin add, approve, change) | operator, pinned Chrome, signed-in route | not run; no driver; product lifecycle gaps above |
| DH-E-UISET-3 | operator, pinned Chrome | not run; no driver |

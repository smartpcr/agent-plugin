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
- the guarded run of the four batch drivers. They are bound (`internal/testkit/scenarios/ui_settings_batch_scenario_test.go`:
  `//dsh:scenario DH-E-UISET-1`, `DH-E-STORAGE-5`, `DH-E-UISET-3`, `DH-E-UISET-4`) and pass locally on Windows
  with Chrome. Substitutions, each an open question: DH-E-UISET-1 edits the live `permission.presets`
  `config.defaultPreset` and DH-E-STORAGE-5 edits the live `personaPrefix`, because tool parallelism and
  `maxInlineTokens` are not live in the tree. DH-E-UISET-3 names its route by a hand edit of `host.conversation`
  after the add, because a launch layer naming the route makes the add refuse the id
  (`storage/settings/providers.go` `routeTaken`). DH-E-UISET-4's process and tool steps run only where an
  unenforced start is accepted (Linux); on Windows they check the page alone;
- on Windows the browser add flow cannot accept an unenforced start (DH-E-EXT-1 (4)), so an added plugin does
  not run there (the process scenario asserts exactly that);
- the guarded run itself. By the operator's decision, the operator runs it on a machine with pinned Chrome
  (`DSH_BROWSER`) and a signed-in route (DH-E-UISET-4 needs `claude-session`) after the batch lands;
- gate lane runs on the evidence commit;
- reviewer approval. The approval-, grant- and permission-sensitive files wait for human review on the pull request.

H-16 and H-17 stay open: account linking and connectors have no control and no route (INV-14).

## Steps

| Step | Deliverable | State |
| --- | --- | --- |
| 43.5 | `internal/ui/settings/plugins.go`: section Plugins, routes `plugin.inspect` (`POST /plugins/inspect`) and `plugin.add` (`POST /plugins`), both the owner's; the requested capabilities are listed unticked; the add re-inspects and refuses a changed digest or an unrequested grant; nothing runs before approval. Each installed plugin can be reviewed again (re-inspects its recorded directory; `plugin.grant`, `POST /plugins/{plugin}/grant`, digest-bound), restarted (`plugin.restart`) and removed (`plugin.remove`, keeps the approved copy and the operator's directory), all the owner's; a ticked `credential.use` takes a `secret://` reference, and an unmapped, malformed or ungranted mapping is refused with nothing written. Each card shows the last exit and the automatic restart count, and a banner when the recorded directory's bytes no longer match the approved digest (the approved copy keeps running). The open page follows status, exits, restarts and source changes through topic `settings.plugins` (polled every second), redrawing only the rows region `#plugins-rows` out of band so an open inspection or review form stays | built |
| 43.6 | `internal/ui/settings/connections.go`: MCP server health and each web provider's availability with its reason; the owner picks the search and fetch provider (or automatic) among the registered ones through route `web.provider` (`PUT /settings/connections`), which writes `web.service`'s live `searchProvider`/`fetchProvider` at the page's revision; the registry takes the change in place (`Reconfigure`). No account-linking or connector control or route (`settings-routes.golden`) | built |
| 43.7 | `internal/ui/settings/permissions.go`: section Permissions. The new-session preset is the live setting `permission.presets` `config.defaultPreset` (now `dsh:"live"`), edited through route `permission.default` (`PUT /settings/permissions`, the owner's, through the settings form with its revision), which redraws only the default card at the new revision so the next save from the same page succeeds and session drafts stay; it offers every preset but `auto`; the config check still refuses `auto`, `custom` and unknown names. Each running session has a switch over every preset (route `permission.set`, `POST /settings/permissions/{sid}`, the owner's, attributed to channel `ui`), which ends that session's grants and leaves the default. Every browser write of a setting (this route, `web.provider` and the generic `/api/settings/{layer}`) is audited as one warning line: who, channel, entry, path, before, after (a secret as `(secret)`) and outcome (`storage/settings/audit.go`). A session whose preset cannot be read stays listed with the error. Shipped presets show catalogue text in both languages; an operator preset shows its own text verbatim | built |
| 43.8 | `internal/ui/settings/skills.go`: section Skills. For each running session, the skills its folder resolves to through `context/skill`, each with class and provider; then shadowed (by which class), disabled and refused definitions; then each source's state | built (read-only; a per-skill switch is open) |
| 43.9 | batch `43.9` in `tools/harness-gate/guarded/batch.go` (`TestBatchOfDHS43`), Windows lane, "scratch homes, pinned Chrome and a signed-in route" | built: drivers `TestLiveSettingFromTwoBrowsers` (UISET-1, two browsers and a second process on one home), `TestSettingsEditChangesARunningHost` (STORAGE-5), `TestProviderKeyNeverLeavesTheStore` (UISET-3), `TestPluginManagedFromTheSettingsPage` (UISET-4; inputs `DSH_SCENARIO_UISET4_LAYER`, `_ROUTE`, `_MODEL`, `_HOST`); the process proof is `//dsh:scenario-form DH-E-UISET-4`. The guarded run is the operator's |

## Checks run

| Check | Command | Result |
| --- | --- | --- |
| Settings sections, routes and goldens (plugins, connections, permissions, skills, nav, route list) | `go -C src/harness test ./internal/ui/settings/` | passed |
| Session switch ends grants and leaves the default; two default saves in a row from the page's own revision; stale save refused and redrawn; auto/custom/unknown refused; guest refused; unreadable preset shown; catalogue vs operator text | `go -C src/harness test ./internal/ui/settings/ -run 'Permission\|Preset\|Session'` | passed |
| Plugin re-approve, restart, remove; changed bytes on re-approval; credential reference mapped, unmapped, malformed, ungranted | `go -C src/harness test ./internal/ui/settings/ -run 'Plugin\|Reapproval\|Credential'` | passed |
| Race run of the touched packages | `go -C src/harness test -race ./internal/ui/settings/ ./internal/ui/msg/ ./internal/human/permission/ ./internal/boot/plugins/ ./internal/storage/settings/` | passed |
| Skills per session with source and why unusable | `go -C src/harness test ./internal/ui/settings/ -run TestSkills` | passed |
| Catalogue keys, permission config, settings form, skill registry | `go -C src/harness test ./internal/ui/msg/ ./internal/human/permission/ ./internal/storage/settings/ ./internal/context/skill/ ./internal/host/routes/settings/` | passed |
| Provider choice saved, back to automatic, unregistered provider, wrong kind and stale revision refused, audited, guest 403; registry reconfigured in place; INV-14 limited to linking/connector controls | `go -C src/harness test ./internal/ui/settings/ ./internal/connect/web/ -run 'Provider\|Reconfigure\|NoAccountLinking'` | passed |
| Source-changed banner, exit and restart reach the open page's stream; no redraw while nothing moves | `go -C src/harness test ./internal/ui/settings/ -run TestSourceChangeAndStatusReachTheOpenPage` | passed |
| Settings writes audited (generic route), secrets never named | `go -C src/harness test ./internal/host/routes/settings/ -run 'Audit'` | passed |
| Race run of this iteration's packages | `go -C src/harness test -race ./internal/ui/settings/ ./internal/ui/msg/ ./internal/connect/web/ ./internal/host/routes/settings/ ./internal/storage/settings/` | passed |
| Built `dsh web` plus stub plugin: inspect runs nothing, the add runs only the approved copy (Linux) or nothing (Windows, no accepted unenforced start), remove stops it and leaves the directory byte-identical | `DSH_BIN=<built dsh> go -C src/harness test -tags scenario ./internal/testkit/scenarios/ -run TestSettingsPluginAddRunsOnlyTheApprovedCopy` | passed on Windows 11 and on WSL Ubuntu 24.04 |
| The four batch drivers, the process proof and the keychain provider scenario, built `dsh`, local Chrome; UISET-4 with placeholder inputs (a `[]` layer, route and model `none`, host `none.invalid`) | `go -C src/harness build -o <tmp>/dsh.exe ./cmd/dsh`; `DSH_BIN=<tmp>/dsh.exe go -C src/harness test -tags scenario ./internal/testkit/scenarios/ -run '^(TestLiveSettingFromTwoBrowsers\|TestSettingsEditChangesARunningHost\|TestProviderKeyNeverLeavesTheStore\|TestPluginManagedFromTheSettingsPage\|TestSettingsPluginAddRunsOnlyTheApprovedCopy\|TestSettingsProviderKeyThroughTheKeychain)$' -v` | passed on Windows 11 (`ok … 191.232s`); reports DH-E-UISET-1, DH-E-STORAGE-5, DH-E-UISET-3, DH-E-UISET-4 and DH-S-43-plugin-add `passed` |
| Plugin rows redraw out of band on the open page (found by the UISET-4 driver: the stream frame had no `hx-swap-oob`, so htmx dropped it) | `go -C src/harness test -race ./internal/ui/settings/ -run 'Plugin\|Live\|Source'` | passed |
| A provider row shows the key's mask alone, never its last characters (the keychain scenario forbids them in any answer) | `go -C src/harness test ./internal/ui/settings/ -run Provider` | passed |
| Build and scenario vet | `go -C src/harness build ./...`; `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/` | passed |
| Scenario index: this stage's files name what they author | `GOWORK=off go -C tools/harness-gate test . -run TestAuthoredScenariosAreIndexedAndCompileButDoNotRun` | fails on 17 files outside this stage (also on `origin/main`); none of this stage's files is listed |
| Batch registration | `GOWORK=off go -C tools/harness-gate test ./guarded/ -run '^TestBatchOfDHS4'` | passed |

Failures that also occur on HEAD (checked on a `git archive HEAD` export), so they say nothing about this stage:
`boot` `TestFiveProfilesRunAsProcessesAndExitCleanly/sdk`, `boot/builtin` `TestReleaseStorage6Seed`, `boot/catalog`
`TestSourceRules`, `boot/launch` `TestEnvPrecedence` and `TestSystemProxyFrozenAsLaunchSource`, `boot/profile`
`TestBuiltinProfilesCompose`, `guarded` `TestBatchACLRoots`, `ui/product` `TestCompositionEqualsInventory` (route
`files.read` collides with `preview.files`). Also failing with no dependency on this stage's packages: `ui/feedbackui` (two rating tests), `ui/interaction`
`TestLiveAnswerAndDenialRedrawFromTheFold`, `ui/term` `TestTerminalTab`, `host/diag` `TestGoWithoutAnAppExitsFatal`.

## Scenarios

| Scenario | Venue | Result |
| --- | --- | --- |
| DH-E-UISET-1 (a live setting from two browsers and a second process) | operator, pinned Chrome | driver bound; passed locally (Windows, Chrome); guarded run pending |
| DH-E-STORAGE-5 | operator, pinned Chrome | driver bound; passed locally (Windows, Chrome); guarded run pending |
| DH-E-UISET-4 (plugin add, approve, change) | operator, pinned Chrome, signed-in route | driver bound; Windows page path passed locally with placeholder inputs; signed-in route and Linux process steps not run |
| DH-S-43-plugin-add (process proof of the add flow) | scenario build, both lanes | passed |
| DH-E-UISET-3 | operator, pinned Chrome | driver bound; passed locally (Windows, Chrome); guarded run pending |

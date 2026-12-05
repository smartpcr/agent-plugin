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
  `//dsh:scenario DH-E-UISET-1`, `DH-E-STORAGE-5`, `DH-E-UISET-3`, `DH-E-UISET-4`); they are implemented
  but not yet run in the guarded venue. UISET-1, STORAGE-5 and UISET-3 pass locally on Windows with Chrome,
  and UISET-1 and STORAGE-5 also on WSL Ubuntu 24.04. The substitutions below were approved by the operator for M4
  (decisions `m4-uiset-live-target` and `live-field-substitution`), because tool parallelism and `maxInlineTokens` are not live in
  the tree (`tools/core/pipeline.go` `MaxParallel`, `boot/builtin/storage.go` `MaxInlineTokens`); making them live belongs to
  their owning areas, not this stage: DH-E-UISET-1 and DH-E-STORAGE-5 share one course (`uisetLive`). Both save the live `tools.prompt`
  `config.personaSuffix` (steps (1) and (2)), and step (5) fixes a broken file and checks it again. Step (3)'s refused value is a
  `permission.presets` `config.defaultPreset` that no preset table holds (422). STORAGE-5 also refuses a save of
  `config.personaPrefix`, which its launch layer sets (409, the overlay). DH-E-UISET-3 names its route by a hand edit of `host.conversation`
  after the add, because a launch layer naming the route makes the add refuse the id
  (`storage/settings/providers.go` `routeTaken`); by the operator's decision (`m4-routetaken`,
  `route-taken-false-positive`) the workaround stays and `routeTaken` is fixed in its owning workstream. DH-E-UISET-4 runs on Linux only (`Needs.OS`), because its
  process, tool and restart steps need a plugin that starts, and Windows refuses an unenforced start; on
  Windows it records `skipped` (a failure when required), never `passed`. Batch 43.9 runs on the WSL and the
  Windows lane; `OnlyOn` binds DH-E-UISET-4 to the WSL lane (approved by the operator: `m4-uiset4-wsl-venue`, `uiset4-venue`), so the Windows lane neither starts nor requires
  it and names it in its log (`TestBatchOfDHS43`, `TestGuardedBatch439RequiresUISET4OnWSLOnly`). The full
  UISET-4 course has not run anywhere: it needs a signed-in route on Linux;
- on Windows the browser add flow cannot accept an unenforced start (DH-E-EXT-1 (4)), so an added plugin does
  not run there (the process scenario asserts exactly that);
- the guarded run itself. By the operator's decision, the operator runs it on a machine with pinned Chrome
  (`DSH_BROWSER`) and a signed-in route (DH-E-UISET-4 needs `claude-session`) after the batch lands;
- gate lane runs on the evidence commit;
- reviewer approval. The approval-, grant- and permission-sensitive files wait for human review on the pull request.

H-16 and H-17 stay open: account linking and connectors have no control and no route (INV-14).

## Operator decisions

| Decision | Answer | Where it applies |
| --- | --- | --- |
| `m4-uiset-live-target`, `live-field-substitution` | accept the `personaSuffix` substitution for M4 | DH-E-UISET-1 and DH-E-STORAGE-5 drivers (`uisetLive`) |
| `m4-uiset4-wsl-venue`, `uiset4-venue` | approve the `OnlyOn` WSL venue for DH-E-UISET-4 | batch 43.9 (`TestBatchOfDHS43`) |
| `m4-routetaken`, `route-taken-false-positive` | keep the hand-edit workaround; fix `routeTaken` in its owning workstream | DH-E-UISET-3 driver |
| `guarded-43-9-runner` | the operator runs batch 43.9 after it lands | step 43.9 |
| `plugin-grant-review` | approve the add flow as implemented (inspect, approve only ticked capabilities at the inspected digest, owner-only routes) | step 43.5 |
| per-session switch | approve: owner-only, per session, channel `ui`, ends that session's grants | step 43.7 |
| default preset from the browser | approve: owner/operator only, every write audited (`storage/settings/audit.go`) | step 43.7 |
| `q4` (item 9) | deferred to a follow-up | outside this stage |

## Steps

| Step | Deliverable | State |
| --- | --- | --- |
| 43.5 | `internal/ui/settings/plugins.go`: section Plugins, routes `plugin.inspect` (`POST /plugins/inspect`) and `plugin.add` (`POST /plugins`), both the owner's; the requested capabilities are listed unticked; the add re-inspects and refuses a changed digest or an unrequested grant; nothing runs before approval. Each installed plugin can be reviewed again (re-inspects its recorded directory; `plugin.grant`, `POST /plugins/{plugin}/grant`, digest-bound), restarted (`plugin.restart`) and removed (`plugin.remove`, keeps the approved copy and the operator's directory), all the owner's; a ticked `credential.use` takes a `secret://` reference, and an unmapped, malformed or ungranted mapping is refused with nothing written. Each card shows the last exit and the automatic restart count, and a banner when the recorded directory's bytes no longer match the approved digest (the approved copy keeps running). The open page follows status, exits, restarts and source changes through topic `settings.plugins` (polled every second), redrawing only the rows region `#plugins-rows` out of band so an open inspection or review form stays | built |
| 43.6 | `internal/ui/settings/connections.go`: MCP server health and each web provider's availability with its reason; the owner picks the search and fetch provider (or automatic) among the registered ones through route `web.provider` (`PUT /settings/connections`), which writes `web.service`'s live `searchProvider`/`fetchProvider` at the page's revision; the registry takes the change in place (`Reconfigure`). No account-linking or connector control or route (`settings-routes.golden`) | built |
| 43.7 | `internal/ui/settings/permissions.go`: section Permissions. The new-session preset is the live setting `permission.presets` `config.defaultPreset` (now `dsh:"live"`), edited through route `permission.default` (`PUT /settings/permissions`, the owner's, through the settings form with its revision), which redraws only the default card at the new revision so the next save from the same page succeeds and session drafts stay; it offers every preset but `auto`; the config check still refuses `auto`, `custom` and unknown names. Each running session has a switch over every preset (route `permission.set`, `POST /settings/permissions/{sid}`, the owner's, attributed to channel `ui`), which ends that session's grants and leaves the default. Every browser write of a setting (this route, `web.provider` and the generic `/api/settings/{layer}`) is audited as one warning line: who, channel, entry, path, before, after (a secret as `(secret)`) and outcome (`storage/settings/audit.go`). A session whose preset cannot be read stays listed with the error. Shipped presets show catalogue text in both languages; an operator preset shows its own text verbatim | built |
| 43.8 | `internal/ui/settings/skills.go`: section Skills. For each running session, the skills its folder resolves to through `context/skill`, each with class and provider; then shadowed (by which class), disabled and refused definitions; then each source's state | built (read-only; a per-skill switch is open) |
| 43.9 | batch `43.9` in `tools/harness-gate/guarded/batch.go` (`TestBatchOfDHS43`), WSL and Windows lanes, DH-E-UISET-4 on the WSL lane only (`OnlyOn`), "scratch homes, pinned Chrome and a signed-in route" | built: drivers `TestLiveSettingFromTwoBrowsers` (UISET-1, two browsers and a second process on one home; the host is a `testhook` build whose probe components report their start counts, and the count must not move across any edit), `TestSettingsEditChangesARunningHost` (STORAGE-5), `TestProviderKeyNeverLeavesTheStore` (UISET-3), `TestPluginManagedFromTheSettingsPage` (UISET-4, Linux only; inputs `DSH_SCENARIO_UISET4_LAYER`, `_ROUTE`, `_MODEL`, `_HOST`; one finished and one denied tool card; the review form and its ticks survive a streamed exit; the new digest runs as a new process); the process proof is `//dsh:scenario-form DH-E-UISET-4`. The guarded run is the operator's |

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
| Current: the four batch drivers, the open-review and process proofs and the keychain provider scenario, built `dsh`, local Chrome | `go -C src/harness build -o <tmp>/dsh.exe ./cmd/dsh`; `DSH_BIN=<tmp>/dsh.exe go -C src/harness test -tags scenario ./internal/testkit/scenarios/ -run '^(TestLiveSettingFromTwoBrowsers\|TestSettingsEditChangesARunningHost\|TestProviderKeyNeverLeavesTheStore\|TestPluginManagedFromTheSettingsPage\|TestPluginReviewKeepsItsTicks\|TestSettingsPluginAddRunsOnlyTheApprovedCopy\|TestSettingsProviderKeyThroughTheKeychain)$' -v` | Windows 11 (`ok … 119.527s`): UISET-1, STORAGE-5, UISET-3, `TestPluginReviewKeepsItsTicks`, DH-S-43-plugin-add and the keychain scenario passed; DH-E-UISET-4 `skipped` (Linux only). WSL Ubuntu 24.04 (`ok … 28.097s`, selector `^(TestLiveSettingFromTwoBrowsers\|TestSettingsEditChangesARunningHost\|TestPluginReviewKeepsItsTicks\|TestSettingsPluginAddRunsOnlyTheApprovedCopy)$`): all four passed |
| Historical, partial: an earlier iteration's DH-E-UISET-4 run on Windows, before the driver became Linux-only, with placeholder inputs (a `[]` layer, route and model `none`, host `none.invalid`) | the same build, `-run '^TestPluginManagedFromTheSettingsPage$'` | passed then (`ok … 191.232s`), but it covered only the page steps; it is not a result of the current driver, which records `skipped` on Windows |
| An open review keeps its report, digest and ticks while the stream redraws the rows under it (crash on Linux, restart status on Windows); the approval then applies | `DSH_BIN=<built dsh> go -C src/harness test -tags scenario ./internal/testkit/scenarios/ -run '^TestPluginReviewKeepsItsTicks$'` | passed on Windows 11 and on WSL Ubuntu 24.04 (row DH-S-43-plugin-review) |
| UISET-1 and STORAGE-5 with probe start counts unchanged across every edit (`testhook` build) | `DSH_BIN=<built dsh> go -C src/harness test -tags scenario ./internal/testkit/scenarios/ -run '^(TestLiveSettingFromTwoBrowsers\|TestSettingsEditChangesARunningHost)$'` | passed on Windows 11 and on WSL Ubuntu 24.04 (Linux: `DSH_BROWSER` Chrome 158, `GOFLAGS=-buildvcs=false`) |
| DH-E-UISET-4 on Windows | `go -C src/harness test -tags scenario ./internal/testkit/scenarios/ -run '^TestPluginManagedFromTheSettingsPage$'` | `skipped` ("runs on linux, not windows") |
| Plugin rows redraw out of band on the open page (found by the UISET-4 driver: the stream frame had no `hx-swap-oob`, so htmx dropped it) | `go -C src/harness test -race ./internal/ui/settings/ -run 'Plugin\|Live\|Source'` | passed |
| A provider row shows the key's mask alone, never its last characters (the keychain scenario forbids them in any answer) | `go -C src/harness test ./internal/ui/settings/ -run Provider` | passed |
| Build and scenario vet | `go -C src/harness build ./...`; `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/` | passed |
| Scenario index: this stage's files name what they author | `GOWORK=off go -C tools/harness-gate test . -run TestAuthoredScenariosAreIndexedAndCompileButDoNotRun` | fails on 17 files outside this stage (also on `origin/main`); none of this stage's files is listed |
| Recheck after the base merge `b7e1f8f1` (origin/main `a083dd9d`): build, scenario vet, race run of every package this stage touches | `go -C src/harness build ./...`; `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/`; `go -C src/harness test -race ./internal/ui/settings/ ./internal/ui/msg/ ./internal/human/permission/ ./internal/boot/plugins/ ./internal/storage/settings/ ./internal/connect/web/ ./internal/host/routes/settings/ ./internal/context/skill/` | passed |
| Batch registration | `GOWORK=off go -C tools/harness-gate test ./guarded/ -run '^TestBatchOfDHS4'` | passed |
| Batch 43.9 on both lanes, DH-E-UISET-4 on the WSL lane only: `OnlyOn` checked by `Select`; the Windows lane's require list and plan leave UISET-4 out and name it | `GOWORK=off go -C tools/harness-gate test ./guarded/ -run '^TestBatchOfDHS43$'`; `GOWORK=off go -C tools/harness-gate test . -run '^TestGuardedBatch439RequiresUISET4OnWSLOnly$'` | passed |

Failures that also occur on HEAD (checked on a `git archive HEAD` export), so they say nothing about this stage:
`boot` `TestFiveProfilesRunAsProcessesAndExitCleanly/sdk`, `boot/builtin` `TestReleaseStorage6Seed`, `boot/catalog`
`TestSourceRules`, `boot/launch` `TestEnvPrecedence` and `TestSystemProxyFrozenAsLaunchSource`, `boot/profile`
`TestBuiltinProfilesCompose`, `guarded` `TestBatchACLRoots`, `ui/product` `TestCompositionEqualsInventory` (route
`files.read` collides with `preview.files`). Also failing with no dependency on this stage's packages: `ui/feedbackui` (two rating tests), `ui/interaction`
`TestLiveAnswerAndDenialRedrawFromTheFold`, `ui/term` `TestTerminalTab`, `host/diag` `TestGoWithoutAnAppExitsFatal`.

## Scenarios

| Scenario | Venue | Result |
| --- | --- | --- |
| DH-E-UISET-1 (a live setting from two browsers and a second process) | operator, pinned Chrome | driver bound; passed locally (Windows and WSL, Chrome) with probe start counts; guarded run pending |
| DH-E-STORAGE-5 | operator, pinned Chrome | driver bound; passed locally (Windows and WSL, Chrome) with probe start counts; guarded run pending |
| DH-E-UISET-4 (plugin add, approve, change) | operator, batch 43.9's WSL lane only (`OnlyOn`), pinned Chrome, signed-in route | driver bound, Linux only; not run (needs a signed-in route on Linux); records `skipped` on Windows |
| DH-S-43-plugin-review (open review survives the rows' stream) | scenario build, both lanes | passed |
| DH-S-43-plugin-add (process proof of the add flow) | scenario build, both lanes | passed |
| DH-E-UISET-3 | operator, pinned Chrome | driver bound; passed locally (Windows, Chrome); guarded run pending |

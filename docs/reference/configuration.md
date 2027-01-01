---
title: Configuration
---

# Configuration

Generated from the build catalogue's config types (builtin.Sets) by `go -C src/harness generate ./tools/catalog`. Do not edit by hand.

Each component's `config` in a layer. Kind is the JSON type; a live field applies on reload without a restart; a secret field is masked in every output.

## agent.driver

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `agents` | array or null |  |  |  |

## agent.persona

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `prefix` | string | yes |  |  |
| `suffix` | string |  |  |  |
| `complete` | boolean |  |  |  |
| `includeRuntimeContext` | boolean or null |  |  |  |
| `suppressContexts` | array or null |  |  |  |

## agent.preset

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `id` | string | yes |  |  |
| `name` | string |  |  |  |
| `description` | string |  |  |  |
| `order` | integer |  |  |  |
| `extends` | string |  |  |  |
| `children` | object |  |  |  |

## agent.presets

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `default` | string | yes |  |  |
| `selectedDefault` | string |  |  |  |

## boot.logging

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `destination` | string |  |  |  |
| `path` | string |  |  |  |
| `level` | string |  |  |  |
| `format` | string |  |  |  |

## browser.service

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `mode` | string |  |  |  |
| `attachEndpoint` | string |  |  |  |
| `maxBrowsers` | integer |  |  |  |
| `allowPrivateAddresses` | boolean |  |  |  |
| `preGrantedOrigins` | array or null |  |  |  |
| `snapshotMaxNodes` | integer |  |  |  |
| `idleTimeout` | string |  |  |  |
| `downloads` | string |  |  |  |

## browser.tools

No fields.

## cli.headless

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `route` | string |  |  |  |
| `model` | string |  |  |  |

## compact.basic

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `auto` | boolean | yes |  |  |
| `thresholdRatio` | number |  |  |  |
| `headroomTokens` | integer |  |  |  |
| `retainRatio` | number |  |  |  |
| `summaryMaxTokens` | integer |  |  |  |
| `summaryEffort` | string |  |  |  |
| `maxConsecutiveFailures` | integer |  |  |  |
| `pruneChars` | integer |  |  |  |

## compact.recall

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `pageSize` | integer |  |  |  |
| `maxEventChars` | integer |  |  |  |

## computer.service

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `allowedSensitiveTargets` | array or null |  |  |  |
| `preGrantedApps` | array or null |  |  |  |

## connector.cli

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `commandTimeout` | string |  |  |  |
| `interactiveTimeout` | string |  |  |  |
| `maxStdoutBytes` | integer |  |  |  |

## connector.skillset

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `root` | string |  |  |  |
| `sets` | array or null |  |  |  |

## context.clock

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `timeZone` | string |  |  |  |
| `refreshInterval` | string |  |  |  |
| `maxZonesPerTurn` | integer |  |  |  |

## context.fileref

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxResults` | integer |  |  |  |
| `maxEntries` | integer |  |  |  |
| `excludedDirectories` | array or null |  |  |  |
| `ignoreFiles` | array or null |  |  |  |

## context.instructions

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxBytes` | integer |  |  |  |
| `maxSourceBytes` | integer |  |  |  |
| `maxTotalSourceBytes` | integer |  |  |  |
| `candidates` | array or null |  |  |  |
| `localCandidates` | array or null |  |  |  |
| `harnessHome` | string |  |  |  |
| `agentsHome` | string |  |  |  |

## context.sessionref

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxReferences` | integer |  |  |  |
| `maxReferenceBytes` | integer |  |  |  |

## context.tmux

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `refreshInterval` | string |  |  |  |
| `timeout` | string |  |  |  |

## dirbrowse.local

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxEntries` | integer |  |  |  |
| `roots` | array or null |  |  |  |

## fs.changes

No fields.

## fs.local

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `lockDir` | string |  |  |  |
| `fixedRoots` | boolean |  |  |  |

## fs.observe

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `enabled` | boolean |  |  |  |

## fs.ssh

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `host` | string | yes |  |  |
| `program` | string |  |  |  |
| `workspace` | string | yes |  |  |
| `locks` | string |  |  |  |

## fs.tools

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `applyPatch` | boolean or null |  |  |  |
| `editor` | object |  |  |  |
| `editor/enabled` | boolean |  |  |  |
| `editor/maxOutputChars` | integer |  |  |  |
| `editor/description` | string |  |  |  |
| `readImage` | boolean or null |  |  |  |
| `tools` | array or null |  |  |  |
| `readLimit` | integer |  |  |  |
| `readMaxLineLength` | integer |  |  |  |
| `readMaxBytes` | integer |  |  |  |
| `textMaxBytes` | integer |  |  |  |
| `globMaxResults` | integer |  |  |  |
| `grepMaxMatches` | integer |  |  |  |
| `grepMaxLineBytes` | integer |  |  |  |
| `spillMaxMatches` | integer |  |  |  |
| `searchMaxBytes` | integer |  |  |  |

## host.auth

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `cookieMaxAge` | string |  |  |  |
| `launchTokenTTL` | string |  |  |  |

## host.conversation

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `pageMinMessages` | integer |  |  |  |
| `pageMinTurns` | integer |  |  |  |
| `pageMaxMessages` | integer |  |  |  |
| `route` | string |  |  |  |
| `models` | array or null |  |  |  |

## host.launch

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `runDir` | string |  |  |  |
| `open` | boolean or null |  |  |  |
| `print` | boolean or null |  |  |  |
| `profile` | string |  |  |  |
| `version` | string |  |  |  |

## host.listen

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `bind` | string |  |  |  |
| `port` | integer or null |  |  |  |
| `tls` | object |  |  |  |
| `tls/certFile` | string |  |  |  |
| `tls/keyFile` | string |  |  |  |
| `allowInsecureRemote` | boolean |  |  |  |
| `trustedHosts` | array or null |  |  |  |
| `allowedPeers` | array or null |  |  |  |
| `publicURL` | string |  |  |  |
| `compression` | object |  |  |  |
| `compression/mode` | string |  |  |  |
| `compression/level` | integer |  |  |  |
| `compression/minBytes` | integer |  |  |  |
| `readHeaderTimeout` | string |  |  |  |
| `idleTimeout` | string |  |  |  |
| `maxHeaderBytes` | integer |  |  |  |
| `shutdownGrace` | string |  |  |  |

## host.openpath

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `enabled` | boolean or null |  |  |  |
| `probeTimeout` | string |  |  |  |
| `launchWatch` | string |  |  |  |
| `refreshAfter` | string |  |  |  |
| `apps` | array or null |  |  |  |

## host.otlplog

No fields.

## host.report

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `gzip` | boolean or null |  |  |  |
| `maxQueue` | integer |  |  |  |
| `maxBatchRecords` | integer |  |  |  |
| `maxRequestBytes` | integer |  |  |  |
| `flushInterval` | string |  |  |  |
| `requestTimeout` | string |  |  |  |

## host.routes.jobs

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `outputFlush` | string |  |  |  |
| `maxFrameBytes` | integer |  |  |  |

## host.routes.sessions

No fields.

## host.routes.workspaces

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `documentsDirectory` | string |  |  |  |

## host.sharing

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `off` | boolean | yes | yes |  |
| `kinds` | object |  | yes |  |

## host.userterm

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `shell` | string |  |  |  |
| `perSession` | integer |  |  |  |
| `reclaim` | string |  |  |  |
| `sweep` | string |  |  |  |

## host.web

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `unloadGrace` | string |  |  |  |
| `heartbeat` | string |  |  |  |
| `writeTimeout` | string |  |  |  |
| `maxAge` | string |  |  |  |
| `replayLimit` | integer |  |  |  |
| `pageEvents` | integer |  |  |  |
| `streamsPerPeer` | integer |  |  |  |
| `interestsPerTab` | integer |  |  |  |
| `tabGrace` | string |  |  |  |
| `reconnectBurst` | integer |  |  |  |
| `reconnectWindow` | string |  |  |  |
| `reconnectGiveUp` | integer |  |  |  |
| `liveMinInterval` | string |  |  |  |
| `maxFormBytes` | integer |  |  |  |
| `handlerTimeout` | string |  |  |  |

## host.wsfiles

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxBytes` | integer |  |  |  |
| `maxFileBytes` | integer |  |  |  |
| `maxLines` | integer |  |  |  |
| `maxEntries` | integer |  |  |  |
| `poll` | string |  |  |  |
| `search` | object |  |  |  |
| `search/maxResults` | integer |  |  |  |
| `search/maxEntries` | integer |  |  |  |
| `search/timeout` | string |  |  |  |

## human.feedback

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxNoteBytes` | integer |  |  |  |
| `maxTextBytes` | integer |  |  |  |
| `maxEventsPerSession` | integer |  |  |  |

## human.secrets

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `backend` | string |  |  |  |

## jobs.goal

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `defaultMaxRounds` | integer |  |  |  |
| `defaultMaxTokens` | integer |  |  |  |
| `defaultMaxDuration` | string |  |  |  |
| `maxObjectiveBytes` | integer |  |  |  |

## jobs.goal-rounds

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `retryFailedRounds` | integer | yes |  |  |
| `retryBackoff` | array or null |  |  |  |
| `maxConsecutiveBudgetRounds` | integer |  |  |  |

## jobs.plan-mode

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `section` | string | yes |  |  |
| `enforcement` | string | yes |  |  |
| `allowTools` | array or null |  |  |  |
| `maxPlanBytes` | integer | yes |  |  |

## jobs.registry

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxConcurrentJobsPerOwner` | integer |  |  |  |
| `retainBytes` | integer |  |  |  |
| `settledRetainBytes` | integer |  |  |  |
| `maxSettledPerOwner` | integer |  |  |  |
| `stopGrace` | string |  |  |  |
| `inlineOutputBytes` | integer |  |  |  |
| `completionDelivery` | string |  |  |  |
| `maxConsecutiveWakes` | integer or null |  |  |  |
| `wakeRefillInterval` | string |  |  |  |

## jobs.schedule

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `fire` | boolean |  |  |  |
| `wakeCap` | string |  |  |  |
| `deliveryHistoryDays` | integer |  |  |  |
| `deliveryHistoryRecords` | integer |  |  |  |
| `newSessionInterval` | string |  |  |  |
| `maxConcurrentNewSessions` | integer |  |  |  |
| `maxActive` | integer |  |  |  |
| `maxPerSession` | integer |  |  |  |
| `maxPromptBytes` | integer |  |  |  |
| `retryBackoff` | array or null |  |  |  |
| `maxDeliveryAttempts` | integer |  |  |  |

## llm.catalogue

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `default` | string | yes |  |  |
| `entries` | array or null | yes |  |  |

## llm.claude-code

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `program` | string |  |  |  |
| `models` | array or null |  |  |  |
| `tempDir` | string |  |  |  |
| `env` | object |  |  |  |
| `maxConcurrent` | integer |  |  |  |

## llm.deepseek

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `baseURL` | string |  |  |  |
| `key` | string |  |  |  |
| `maxConcurrent` | integer |  |  |  |
| `compat` | string |  |  |  |
| `listing` | string |  |  |  |
| `credential` | string |  |  |  |

## llm.gemini

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `route` | string |  |  |  |
| `baseURL` | string |  |  |  |
| `key` | string |  |  |  |
| `models` | array or null | yes |  |  |
| `maxConcurrent` | integer |  |  |  |

## llm.openai-chat

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `route` | string |  |  |  |
| `baseURL` | string |  |  |  |
| `key` | string |  |  |  |
| `models` | array or null | yes |  |  |
| `maxConcurrent` | integer |  |  |  |

## llm.openai-responses

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `route` | string |  |  |  |
| `baseURL` | string |  |  |  |
| `key` | string |  |  |  |
| `models` | array or null | yes |  |  |
| `maxConcurrent` | integer |  |  |  |

## llm.replay

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `scenario` | string | yes |  |  |
| `mode` | string |  |  |  |
| `route` | string |  |  |  |
| `model` | string |  |  |  |
| `requests` | string |  |  |  |
| `pace` | object or null |  |  |  |
| `pace/every` | string | yes |  |  |
| `pace/deltas` | integer | yes |  |  |

## lsp.service

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `routes` | object |  |  |  |
| `diagnosticsWait` | string |  |  |  |
| `maxSymbols` | integer |  |  |  |
| `maxDiagnostics` | integer |  |  |  |

## lsp.stdio

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `servers` | object |  |  |  |

## mcp.fleet

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `servers` | object |  |  |  |
| `deferAbove` | integer |  |  |  |
| `maxInstructionBytes` | integer |  |  |  |
| `connectors` | object |  |  |  |

## office.libreoffice

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `path` | string |  |  |  |
| `confinement` | string |  |  |  |
| `reprobeInterval` | string |  |  |  |
| `minVersion` | string |  |  |  |

## office.service

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxConcurrent` | integer |  |  |  |
| `maxQueued` | integer |  |  |  |
| `maxReaders` | integer |  |  |  |
| `queueWait` | string |  |  |  |
| `timeout` | string |  |  |  |
| `maxInputBytes` | integer |  |  |  |
| `maxOutputBytes` | integer |  |  |  |
| `maxSourceBytes` | integer |  |  |  |
| `maxCachedEntries` | integer |  |  |  |
| `maxCachedBytes` | integer |  |  |  |
| `maxSourceEntries` | integer |  |  |  |
| `maxArchiveEntries` | integer |  |  |  |
| `maxUncompressedBytes` | integer |  |  |  |
| `fontDirs` | array or null |  |  |  |

## office.tools

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `activationSkills` | array or null |  |  |  |
| `maxImages` | integer |  |  |  |
| `maxImagePixels` | integer |  |  |  |
| `maxImageDimension` | integer |  |  |  |
| `maxImageBytes` | integer |  |  |  |

## permission.presets

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `presets` | array or null |  |  |  |
| `defaultPreset` | string |  | yes |  |

## plugin.entry

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `dir` | string | yes |  |  |
| `digest` | string | yes |  |  |
| `version` | string | yes |  |  |
| `grants` | array or null |  |  |  |
| `credentials` | object |  |  |  |
| `acceptUnenforced` | boolean |  |  |  |
| `generation` | integer |  |  |  |

## plugin.host

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `modelAuthored` | string |  | yes |  |

## program.mode

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `hosts` | array or null |  |  |  |
| `example` | boolean or null |  |  |  |

## sandbox.local

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `probeTimeout` | string |  |  |  |
| `launchTimeout` | string |  |  |  |
| `backends` | array or null |  |  |  |
| `canaryDir` | string |  |  |  |
| `home` | string |  |  |  |

## sandbox.policy

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `defaultMode` | string |  |  |  |
| `extraWriteRoots` | array or null |  |  |  |
| `network` | string |  |  |  |
| `require` | string |  |  |  |
| `platform` | string |  |  |  |

## session.logupload

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `enabled` | boolean |  |  |  |
| `maxBytes` | integer |  |  |  |

## session.title

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `title` | object |  |  |  |
| `title/fallbackMaxWords` | integer |  |  |  |
| `title/fallbackMaxBytes` | integer |  |  |  |
| `title/maxTitleBytes` | integer |  |  |  |
| `title/provider` | string |  |  |  |
| `generator` | object |  |  |  |
| `generator/targetWords` | integer |  |  |  |
| `generator/targetCJKCharacters` | integer |  |  |  |
| `generator/maxInputBytes` | integer |  |  |  |
| `generator/maxOutputTokens` | integer |  |  |  |
| `generator/timeout` | string |  |  |  |
| `generator/route` | string |  |  |  |
| `generator/reasoningEffort` | string |  |  |  |

## session.tools

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `hidden` | boolean |  |  |  |
| `all_workspaces` | boolean |  |  |  |

## session.upload

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxBatchRecords` | integer |  |  |  |
| `maxRecords` | integer |  |  |  |
| `maxAttempts` | integer |  |  |  |

## shellexec.ssh

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `bash` | string |  |  |  |
| `terminal` | string |  |  |  |

## shellexec.tools-persistent

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `backend` | string | yes |  |  |
| `path` | string |  |  |  |
| `timeout` | string |  |  |  |
| `maxTimeout` | string |  |  |  |
| `outputBytes` | integer |  |  |  |
| `description` | string |  |  |  |
| `grace` | string |  |  |  |
| `openTimeout` | string |  |  |  |
| `runDir` | string |  |  |  |

## skill.filesystem

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `includeProjectRoots` | boolean | yes |  |  |
| `includeUserRoots` | boolean | yes |  |  |
| `customDirs` | array or null |  |  |  |
| `harnessHome` | string |  |  |  |
| `agentsHome` | string |  |  |  |
| `projectRootMarkers` | array or null |  |  |  |

## skill.registry

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `cacheEntries` | integer |  |  |  |
| `providerTimeout` | string |  |  |  |
| `disabled` | array or null |  |  |  |

## skill.tool

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `descriptionMaxLength` | integer |  |  |  |
| `maxBodyBytes` | integer |  |  |  |
| `maxResourceEntries` | integer |  |  |  |

## storage.attachments

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxFileBytes` | integer |  |  |  |

## storage.retention

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `intervalHours` | integer |  |  |  |
| `graceHours` | integer |  |  |  |
| `spillMaxAgeHours` | integer or null |  |  |  |
| `batch` | integer |  |  |  |

## storage.spill

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxAgeHours` | integer or null |  |  |  |
| `maxSaveBytes` | integer |  |  |  |

## storage.spill.policy

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxInlineTokens` | integer |  |  |  |
| `imageTokenFallback` | integer |  |  |  |
| `readTool` | string |  |  |  |

## subagent.acp

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `name` | string |  |  |  |
| `command` | string | yes |  |  |
| `args` | array or null |  |  |  |
| `permission` | string |  |  |  |
| `env` | array or null |  |  |  |
| `maxDuration` | string |  |  |  |
| `stopGrace` | string |  |  |  |

## subagent.claude-code

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `name` | string |  |  |  |
| `command` | string |  |  |  |
| `model` | string |  |  |  |
| `mode` | string |  |  |  |
| `env` | array or null |  |  |  |
| `maxDuration` | string |  |  |  |
| `stopGrace` | string |  |  |  |

## subagent.codex

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `name` | string |  |  |  |
| `command` | string |  |  |  |
| `model` | string |  |  |  |
| `mode` | string |  |  |  |
| `env` | array or null |  |  |  |
| `maxDuration` | string |  |  |  |
| `stopGrace` | string |  |  |  |

## subagent.manager

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxActive` | integer |  |  |  |
| `maxDepth` | integer |  |  |  |
| `maxStartsPerTree` | integer |  |  |  |
| `noticeMaxBytes` | integer |  |  |  |

## subagent.sdk-child

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `name` | string |  |  |  |
| `binary` | string |  |  |  |
| `profile` | string |  |  |  |
| `home` | string | yes |  |  |
| `env` | array or null |  |  |  |
| `maxDuration` | string |  |  |  |
| `stopGrace` | string |  |  |  |

## subagent.tools

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxMessageBytes` | integer |  |  |  |

## team.board

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxTasks` | integer |  |  |  |
| `defaultEnabled` | boolean |  |  |  |
| `releaseOnOwnerFailure` | boolean or null |  |  |  |

## team.tools

No fields.

## terminal.service

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `sendTimeout` | string |  |  |  |
| `idleSilence` | string |  |  |  |
| `closeTimeout` | string |  |  |  |

## tool.ask-user

No fields.

## tool.jobs

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `waitTimeout` | string |  |  |  |
| `maxWaitTimeout` | string |  |  |  |

## tool.lsp

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxLocations` | integer |  |  |  |
| `maxResultBytes` | integer |  |  |  |
| `timeout` | string |  |  |  |

## tool.present

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxFiles` | integer |  |  |  |
| `showsLinks` | boolean |  |  |  |
| `showsCards` | boolean |  |  |  |

## tool.subagent

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `instance` | string |  |  |  |
| `description` | string |  |  |  |
| `fork` | boolean |  |  |  |
| `preset` | string |  |  |  |
| `presets` | array or null |  |  |  |
| `routes` | array or null |  |  |  |
| `noticeMaxBytes` | integer |  |  |  |
| `runner` | string |  |  |  |
| `isolation` | string |  |  |  |

## tool.todo

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `allowParallelInProgress` | boolean or null | yes |  |  |

## tool.web

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `fetchApproval` | string |  |  |  |

## tools.endpoint

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `nestedCallsPerMinute` | integer |  |  |  |
| `maxNestedCalls` | integer |  |  |  |
| `maxPending` | integer |  |  |  |
| `maxParallelNested` | integer |  |  |  |
| `maxNestedValueBytes` | integer |  |  |  |
| `maxConnections` | integer |  |  |  |
| `requestTimeout` | string |  |  |  |

## tools.prompt

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `includeHarnessIdentity` | boolean | yes |  |  |
| `includeRuntimeContext` | boolean | yes |  |  |
| `personaPrefix` | string | yes | yes |  |
| `personaSuffix` | string | yes | yes |  |
| `toolOrder` | array or null |  |  |  |

## tools.repeat-guard

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `thresholds` | array or null |  |  |  |
| `repeatEvery` | integer or null |  |  |  |
| `blockAt` | integer |  |  |  |
| `stopAt` | integer |  |  |  |
| `include` | array or null |  |  |  |
| `exclude` | array or null |  |  |  |
| `argumentsPreviewChars` | integer |  |  |  |

## translate.model

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `route` | string |  |  |  |
| `model` | string |  |  |  |
| `maxOutputTokens` | integer |  |  |  |
| `timeout` | string |  |  |  |

## translate.service

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxTextRunes` | integer |  |  |  |
| `timeout` | string |  |  |  |

## translate.view

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `provider` | string |  |  |  |
| `targetLanguage` | string |  |  |  |

## translate.web

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `enabled` | boolean |  |  |  |
| `bingEndpoint` | string |  |  |  |
| `googleEndpoint` | string |  |  |  |
| `maxResponseBytes` | integer |  |  |  |

## ui.brand

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `name` | string |  |  |  |
| `mark` | string |  |  |  |

## ui.product

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `stopFromUI` | boolean or null |  |  |  |
| `installHint` | boolean or null |  |  |  |

## ui.setup

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `enabled` | boolean or null |  |  |  |

## ui.theme

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `default` | string |  |  |  |

## ui.trajectory.values

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxResultsPerSession` | integer |  |  |  |
| `maxValueBytes` | integer |  |  |  |
| `maxBytesPerSession` | integer |  |  |  |

## ui.transcript

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `pageMinMessages` | integer |  |  |  |
| `pageMinTurns` | integer |  |  |  |
| `pageMaxMessages` | integer |  |  |  |

## update.check

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `check` | boolean | yes |  |  |
| `channel` | string |  |  |  |

## util.egress

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `extraCACerts` | array or null |  |  |  |

## util.watch

Type `watch.Options` is set by code, not in a layer.

## web.fetch.http

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxResponseBytes` | integer |  |  |  |
| `maxBodyChars` | integer |  |  |  |
| `maxFileBytes` | integer |  |  |  |
| `timeout` | string |  |  |  |
| `maxRedirects` | integer |  |  |  |
| `allowDestinations` | array or null |  |  |  |

## web.service

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `searchProvider` | string |  | yes |  |
| `fetchProvider` | string |  | yes |  |
| `searchPreference` | array or null |  |  |  |

## web.vendor.api

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `count` | integer |  |  |  |
| `requestsPerSecond` | integer |  |  |  |
| `sendOriginalQuestion` | boolean |  |  |  |
| `searchBilling` | string |  |  |  |
| `fetchBilling` | string |  |  |  |
| `searchBaseURL` | string |  |  |  |
| `fetchBaseURL` | string |  |  |  |
| `searchCredential` | string |  |  |  |
| `fetchCredential` | string |  |  |  |
| `inferenceOrigin` | string |  |  |  |

## web.vendor.search

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `credential` | string |  |  |  |
| `baseURL` | string |  |  |  |
| `model` | string |  |  |  |
| `apiVersion` | string |  |  |  |
| `maxTokens` | integer |  |  |  |
| `maxUses` | integer |  |  |  |
| `inferenceOrigin` | string |  |  |  |

## wire.sdk

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `permissionPresets` | boolean |  |  |  |
| `clientTools` | boolean |  |  |  |

## wire.stdio

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `writeStall` | string |  |  |  |

## workflow.agent

No fields.

## workflow.engine

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxConcurrentAgents` | integer |  |  |  |
| `maxTotalAgents` | integer |  |  |  |
| `defaultRuntime` | string |  |  |  |
| `maxRuntime` | string |  |  |  |
| `grace` | string |  |  |  |
| `settleTimeout` | string |  |  |  |
| `maxScriptBytes` | integer |  |  |  |
| `maxArgsBytes` | integer |  |  |  |
| `maxStdoutBytes` | integer |  |  |  |
| `narrationLines` | integer |  |  |  |

## workflow.tools

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `toolName` | string |  |  |  |
| `maxResultBytes` | integer |  |  |  |

## x.autoreview

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `timeout` | string |  |  |  |

## x.browser.cdp

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `path` | string |  |  |  |
| `headless` | boolean or null |  |  |  |
| `startTimeout` | string |  |  |  |
| `callTimeout` | string |  |  |  |

## x.browser.mcp

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `recipe` | string | yes |  |  |
| `command` | string |  |  |  |
| `args` | array or null |  |  |  |
| `serverEntry` | string |  |  |  |
| `headless` | boolean or null |  |  |  |
| `executablePath` | string |  |  |  |
| `callTimeout` | string |  |  |  |
| `allowPrivateAddresses` | boolean |  |  |  |

## x.chatimport

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxSessions` | integer |  |  |  |
| `maxArchiveBytes` | integer |  |  |  |
| `maxEntryBytes` | integer |  |  |  |

## x.computer.mcp

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `recipe` | string |  |  |  |
| `command` | string |  |  |  |
| `args` | array or null |  |  |  |
| `callTimeout` | string |  |  |  |
| `maxRestarts` | integer |  |  |  |
| `network` | boolean |  |  |  |
| `unconfined` | boolean |  |  |  |
| `snapshotMaxNodes` | integer |  |  |  |
| `snapshotMaxDepth` | integer |  |  |  |

## x.feature-guide

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `language` | string |  |  |  |

## x.forge.bind

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `discoveryTimeout` | string |  |  |  |
| `maxScanBytes` | integer |  |  |  |

## x.forge.github

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `hosts` | array or null |  |  |  |
| `timeout` | string |  |  |  |
| `maxOutputBytes` | integer |  |  |  |
| `maxConcurrentRequests` | integer |  |  |  |

## x.forge.gitlab

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `hosts` | array or null |  |  |  |
| `timeout` | string |  |  |  |
| `maxOutputBytes` | integer |  |  |  |
| `maxConcurrentRequests` | integer |  |  |  |

## x.forge.registry

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `activeInterval` | string |  |  |  |
| `idleInterval` | string |  |  |  |
| `maxBackoff` | string |  |  |  |
| `fetchTimeout` | string |  |  |  |

## x.forge.ui

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `refreshThrottle` | string |  |  |  |
| `gitTimeout` | string |  |  |  |
| `grace` | string |  |  |  |
| `maxOutputBytes` | integer |  |  |  |
| `readinessTimeout` | string |  |  |  |
| `maxBranches` | integer |  |  |  |
| `maxUntrackedFiles` | integer |  |  |  |

## x.hooks

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `sources` | array or null |  |  |  |
| `discoverProject` | boolean |  |  |  |
| `trusted` | array or null |  | yes |  |
| `timeouts` | object |  |  |  |
| `timeouts/default` | string |  |  |  |
| `timeouts/prompt` | string |  |  |  |
| `timeouts/sessionStart` | string |  |  |  |
| `onFailure` | string |  |  |  |
| `maxStopContinuations` | integer |  |  |  |
| `maxParallel` | integer |  |  |  |
| `maxOutputBytes` | integer |  |  |  |
| `maxContextBytes` | integer |  |  |  |
| `stderrSummaryBytes` | integer |  |  |  |
| `toolAliases` | object |  |  |  |
| `bash` | string |  |  |  |

## x.inspect.http

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxExchanges` | integer |  |  |  |
| `maxTotalBytes` | integer |  |  |  |
| `bodies` | boolean |  |  |  |
| `maxBodyBytes` | integer |  |  |  |

## x.inspect.log

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `logPageSize` | integer |  |  |  |

## x.inspect.profile

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `enabled` | boolean |  |  |  |
| `maxSeconds` | integer |  |  |  |

## x.inspect.tree

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxTreeNodes` | integer |  |  |  |

## x.oar

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `name` | string |  |  |  |
| `runtime` | string | yes |  |  |
| `node` | string |  |  |  |
| `package` | string |  |  |  |
| `model` | string |  |  |  |
| `effort` | string |  |  |  |
| `launchArgs` | array or null |  |  |  |
| `allowPermissionBypass` | boolean |  |  |  |
| `env` | object |  |  |  |
| `maxDuration` | string |  |  |  |
| `stopGrace` | string |  |  |  |

## x.ralph

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `provider` | string |  |  |  |
| `maxRounds` | integer |  |  |  |
| `maxHandoffBytes` | integer |  |  |  |
| `maxResultBytes` | integer |  |  |  |
| `roundRetries` | integer or null |  |  |  |
| `maxDuration` | string |  |  |  |
| `maxTokens` | integer |  |  |  |

## x.recall.tools

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxSearchResults` | integer |  |  |  |
| `searchTimeout` | string |  |  |  |

## x.session-share

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `defaultLifetime` | string |  |  |  |
| `maxLifetime` | string |  |  |  |
| `inviteTTL` | string |  |  |  |
| `maxShares` | integer |  |  |  |
| `auditKept` | integer |  |  |  |

## x.speech

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `defaultProvider` | string |  | yes |  |
| `language` | string |  | yes |  |
| `maxAudioBytes` | integer |  |  |  |
| `maxDurationSeconds` | integer |  |  |  |

## x.speech.command

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `id` | string |  |  |  |
| `name` | string |  |  |  |
| `command` | string | yes |  |  |
| `args` | array or null | yes |  |  |
| `languages` | array or null |  |  |  |
| `output` | string |  |  |  |
| `timeout` | string |  |  |  |
| `maxPending` | integer |  |  |  |
| `maxOutputBytes` | integer |  |  |  |
| `confinement` | string |  |  |  |

## x.speech.remote

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `id` | string |  |  |  |
| `name` | string |  |  |  |
| `url` | string | yes |  |  |
| `model` | string |  |  |  |
| `credential` | string |  |  |  |
| `languages` | array or null |  |  |  |
| `timeout` | string |  |  |  |

## x.stats

No fields.

## x.terminal.tools

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `enableBackground` | boolean or null |  |  |  |
| `maxResultBytes` | integer |  |  |  |
| `readUserTerminals` | boolean |  |  |  |

## x.timeline.reports

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `reports` | boolean | yes | yes |  |
| `interval` | string |  |  |  |
| `rollupFactors` | array or null |  |  |  |
| `maxConcurrent` | integer |  |  |  |
| `timeout` | string |  |  |  |
| `maxResponseBytes` | integer |  |  |  |
| `reportMaxTokens` | integer |  |  |  |
| `route` | string |  |  |  |
| `reasoningEffort` | string |  |  |  |
| `language` | string |  |  |  |
| `reportGuidance` | string |  |  |  |
| `levelGuidance` | string |  |  |  |

## x.timeline.tree

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `replaceTodo` | boolean or null |  |  |  |
| `reminderSteps` | integer |  |  |  |
| `maxTasks` | integer |  |  |  |
| `maxTrees` | integer |  |  |  |
| `maxDiscussions` | integer |  |  |  |
| `taskGuidance` | string |  |  |  |

## x.voice-input

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `maxBytes` | integer |  |  |  |
| `maxSeconds` | integer |  |  |  |

## x.webhook

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `listen` | object | yes |  |  |
| `listen/addr` | string | yes |  |  |
| `listen/tls` | object |  |  |  |
| `listen/tls/certFile` | string |  |  |  |
| `listen/tls/keyFile` | string |  |  |  |
| `listen/trustedHosts` | array or null |  |  |  |
| `listen/allowedPeers` | array or null |  |  |  |
| `rules` | array or null |  |  |  |
| `allowedPresets` | array or null |  |  |  |
| `maxActive` | integer |  |  |  |
| `maxPerHour` | integer |  |  |  |
| `dedupWindow` | string |  |  |  |
| `ruleTimeout` | string |  |  |  |

## x.webhook.github

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `source` | string | yes |  |  |
| `path` | string | yes |  |  |
| `secret` | object | yes |  |  |
| `maxBodyBytes` | integer |  |  |  |

## x.worktree.service

| Field | Kind | Required | Live | Secret |
|---|---|---|---|---|
| `retainOnArchive` | boolean |  |  |  |
| `directory` | string |  |  |  |
| `namePrefix` | string |  |  |  |
| `gitCommand` | string |  |  |  |
| `timeout` | string |  |  |  |
| `grace` | string |  |  |  |
| `maxOutputBytes` | integer |  |  |  |
| `reapInterval` | string |  |  |  |

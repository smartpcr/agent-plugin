---
title: Services
---

# Services

Generated from the build catalogue (builtin.Sets) by `go -C src/harness generate ./tools/catalog`. Do not edit by hand.

## Services

A service is a key a component provides to the tree; another component injects it by name.

| Service | Provided by |
|---|---|
| `agent.agents` | `agent.registry` |
| `agent.presets` | `agent.presets` |
| `browser.service` | `browser.service` |
| `computer.service` | `computer.service` |
| `connector.cli` | `connector.cli` |
| `connector.skillset` | `connector.skillset` |
| `context.fileref` | `context.fileref` |
| `context.request` | `context.instructions` |
| `dirbrowse` | `dirbrowse.local` |
| `egress` | `util.egress` |
| `forge` | `x.forge.registry` |
| `forge.bind` | `x.forge.bind` |
| `fs` | `fs.local`, `fs.ssh` |
| `fs.changes` | `fs.changes` |
| `fs.observe` | `fs.observe` |
| `fs.ops` | `fs.ops` |
| `fs.ops.precondition` | `fs.observe` |
| `goal.service` | `jobs.goal` |
| `host.access` | `host.access` |
| `host.auth` | `host.auth` |
| `host.conversation` | `host.conversation` |
| `host.inspect` | `host.inspect` |
| `host.inventory` | `host.inventory` |
| `host.launch` | `host.launch` |
| `host.listen` | `host.listen` |
| `host.openpath` | `host.openpath` |
| `host.otlplog` | `host.otlplog` |
| `host.report` | `host.report` |
| `host.routes.sessions.drafts` | `ui.composer` |
| `host.routes.settings.view` | `ui.settings` |
| `host.sharing.configured` | `host.sharing` |
| `host.stream` | `host.stream` |
| `host.userterm` | `host.userterm` |
| `host.web` | `host.web` |
| `host.wsfiles` | `host.wsfiles` |
| `human.approval` | `cli.headless`, `human.approval`, `wire.acp`, `wire.sdk` |
| `human.command` | `cli.headless`, `wire.sdk` |
| `human.feedback` | `human.feedback` |
| `human.interactions` | `cli.headless`, `human.interactions`, `wire.acp`, `wire.sdk` |
| `human.question` | `ui.interaction.questions` |
| `jobs.plan-mode` | `jobs.plan-mode` |
| `jobs.registry` | `jobs.registry` |
| `llm.catalogue` | `llm.catalogue` |
| `llm.contributions` | `llm.runtime` |
| `llm.runtime` | `llm.runtime` |
| `lsp` | `lsp.service` |
| `mcp.fleet.accounts` | `mcp.fleet` |
| `mcp.fleet.health` | `mcp.fleet` |
| `mcp.fleet.service` | `mcp.fleet` |
| `office.engine` | `office.libreoffice` |
| `office.service` | `office.service` |
| `permission.presets` | `permission.presets` |
| `permission.reviewer` | `x.autoreview` |
| `permission.selections` | `permission.guard` |
| `plugin` | `plugin.host` |
| `product.service` | `ui.product` |
| `sandbox` | `sandbox.local`, `shellexec.ssh` |
| `sandbox.policy` | `sandbox.policy` |
| `schedule.activator` | `wire.sdk` |
| `schedule.service` | `jobs.schedule` |
| `secret.store` | `human.secrets` |
| `session.core` | `session.core` |
| `session.logupload` | `session.logupload` |
| `session.scope` | `session.scope` |
| `session.store` | `session.store` |
| `session.title` | `session.title` |
| `session.upload` | `session.upload` |
| `session.views` | `session.views` |
| `session.workdir` | `session.workdir` |
| `session.workdir.service` | `session.workdir` |
| `shellexec` | `shellexec.ssh` |
| `skill.registry` | `skill.registry` |
| `storage.attachments` | `storage.attachments` |
| `storage.db` | `storage.db` |
| `storage.default-model` | `storage.default-model` |
| `storage.retention` | `storage.retention` |
| `storage.spill` | `storage.spill` |
| `subagent.manager` | `subagent.manager` |
| `team.board` | `team.board` |
| `timeline` | `x.timeline.tree` |
| `tools` | `tools.registry` |
| `tools.prompt` | `tools.prompt` |
| `tools.repeat-guard` | `tools.repeat-guard` |
| `translate` | `translate.service` |
| `ui.brand` | `ui.brand` |
| `ui.complete` | `ui.composer` |
| `ui.composer` | `ui.composer` |
| `ui.interaction.answerer` | `ui.interaction` |
| `ui.keys` | `ui.keys` |
| `ui.menu.registry` | `ui.menu` |
| `ui.nav` | `ui.nav` |
| `ui.openin.choice` | `ui.openin` |
| `ui.prefs` | `ui.prefs` |
| `ui.setup` | `ui.setup` |
| `ui.shell` | `ui.shell` |
| `ui.side` | `ui.side` |
| `ui.theme` | `ui.theme` |
| `ui.trajectory.values` | `ui.trajectory.values` |
| `ui.transcript` | `ui.transcript` |
| `update.Status` | `update.check` |
| `watch` | `util.watch` |
| `web` | `web.service` |
| `wire.stdio` | `wire.stdio` |
| `workflow.engine` | `workflow.engine` |
| `world.ssh.connection` | `fs.ssh` |
| `world.terminal` | `terminal.service` |
| `x.chatimport` | `x.chatimport` |
| `x.hooks` | `x.hooks` |
| `x.session-share` | `x.session-share` |
| `x.speech` | `x.speech` |
| `x.webhook` | `x.webhook` |
| `x.webhook.ingress` | `x.webhook` |
| `x.worktree.service` | `x.worktree.service` |

## Components

Every component a layer may name, the config type it takes, the services it provides and the platforms it is built for.

| Component | Config | Provides | View | Platforms |
|---|---|---|---|---|
| `agent.driver` | `driver.Config` |  |  | all |
| `agent.persona` | `persona.Config` |  |  | all |
| `agent.preset` | `agentpreset.Declaration` |  |  | all |
| `agent.presets` | `agentpreset.Config` | `agent.presets` |  | all |
| `agent.registry` |  | `agent.agents` |  | all |
| `boot.logging` | `logging.Config` |  |  | all |
| `boot.plugins.tool` |  |  |  | all |
| `browser.service` | `browser.Config` | `browser.service` |  | all |
| `browser.tools` | `struct {}` |  |  | all |
| `cli.headless` | `headless.Config` | `human.interactions`, `human.approval`, `human.command` |  | all |
| `compact.basic` | `builtin.CompactConfig` |  |  | all |
| `compact.recall` | `recall.Config` |  |  | all |
| `computer.service` | `computer.Config` | `computer.service` |  | all |
| `computer.tools` |  |  |  | all |
| `connector.cli` | `cliaccount.Limits` | `connector.cli` |  | all |
| `connector.skillset` | `skillset.Config` | `connector.skillset` |  | all |
| `context.clock` | `builtin.ClockConfig` |  |  | all |
| `context.fileref` | `fileref.Config` | `context.fileref` |  | all |
| `context.instructions` | `instructions.Config` | `context.request` |  | all |
| `context.sessionref` | `sessionref.Config` |  |  | all |
| `context.tmux` | `tmux.Config` |  |  | all |
| `dirbrowse.local` | `dirbrowse.Config` | `dirbrowse` |  | all |
| `fs.changes` | `changes.Config` | `fs.changes` |  | all |
| `fs.local` | `local.Options` | `fs` |  | all |
| `fs.observe` | `observe.Config` | `fs.observe`, `fs.ops.precondition` |  | all |
| `fs.ops` |  | `fs.ops` |  | all |
| `fs.ssh` | `remotefs.Config` | `fs`, `world.ssh.connection` |  | all |
| `fs.tools` | `tools.Config` |  |  | all |
| `host.access` |  | `host.access` |  | all |
| `host.assets` |  |  |  | all |
| `host.auth` | `auth.Config` | `host.auth` |  | all |
| `host.conversation` | `conversation.Config` | `host.conversation` |  | all |
| `host.inspect` |  | `host.inspect` |  | all |
| `host.inspect.route` |  |  |  | all |
| `host.inventory` |  | `host.inventory` |  | all |
| `host.launch` | `launch.Config` | `host.launch` |  | all |
| `host.listen` | `listen.Config` | `host.listen` |  | all |
| `host.openpath` | `openpath.Config` | `host.openpath` |  | all |
| `host.otlplog` | `struct {}` | `host.otlplog` |  | all |
| `host.report` | `report.Config` | `host.report` |  | all |
| `host.routes.creator` |  |  |  | all |
| `host.routes.files` |  |  |  | all |
| `host.routes.jobs` | `jobs.Config` |  |  | all |
| `host.routes.openin` |  |  |  | all |
| `host.routes.sessions` | `sessions.Config` |  |  | all |
| `host.routes.settings` |  |  |  | all |
| `host.routes.terminals` |  |  |  | all |
| `host.routes.workspaces` | `workspaces.Config` |  |  | all |
| `host.sharing` | `sharing.Config` | `host.sharing.configured` |  | all |
| `host.stream` |  | `host.stream` |  | all |
| `host.userterm` | `userterm.Config` | `host.userterm` |  | all |
| `host.web` | `web.Config` | `host.web` |  | all |
| `host.wsfiles` | `wsfiles.Config` | `host.wsfiles` |  | all |
| `human.approval` |  | `human.approval` |  | all |
| `human.feedback` | `feedback.Config` | `human.feedback` |  | all |
| `human.interactions` |  | `human.interactions` |  | all |
| `human.secrets` | `file.Config` | `secret.store` |  | all |
| `jobs.goal` | `goal.Config` | `goal.service` |  | all |
| `jobs.goal-rounds` | `rounds.Config` |  |  | all |
| `jobs.plan-mode` | `plan.Config` | `jobs.plan-mode` |  | all |
| `jobs.registry` | `local.Config` | `jobs.registry` |  | all |
| `jobs.schedule` | `schedule.Config` | `schedule.service` |  | all |
| `llm.catalogue` | `builtin.CatalogueConfig` | `llm.catalogue` |  | all |
| `llm.claude-code` | `builtin.ClaudeCodeConfig` |  |  | all |
| `llm.deepseek` | `builtin.DeepSeekConfig` |  |  | all |
| `llm.gemini` | `builtin.KeyedConfig` |  |  | all |
| `llm.openai-chat` | `builtin.KeyedConfig` |  |  | all |
| `llm.openai-responses` | `builtin.KeyedConfig` |  |  | all |
| `llm.replay` | `replay.Config` |  |  | all |
| `llm.runtime` |  | `llm.runtime`, `llm.contributions` |  | all |
| `lsp.service` | `lsp.Config` | `lsp` |  | all |
| `lsp.stdio` | `stdio.Config` |  |  | all |
| `mcp.fleet` | `mcp.Config` | `mcp.fleet.health`, `mcp.fleet.service`, `mcp.fleet.accounts` |  | all |
| `office.libreoffice` | `soffice.Config` | `office.engine` |  | all |
| `office.service` | `core.Config` | `office.service` |  | all |
| `office.tools` | `tools.Config` |  |  | all |
| `permission.guard` |  | `permission.selections` |  | all |
| `permission.presets` | `permission.Config` | `permission.presets` |  | all |
| `plugin.entry` | `plugin.Entry` |  |  | all |
| `plugin.host` | `host.Config` | `plugin` |  | all |
| `program.mode` | `program.Config` |  |  | all |
| `sandbox.local` | `local.Config` | `sandbox` |  | all |
| `sandbox.policy` | `policy.Config` | `sandbox.policy` |  | all |
| `session.core` |  | `session.core` |  | all |
| `session.logupload` | `logupload.Config` | `session.logupload` |  | all |
| `session.scope` |  | `session.scope` |  | all |
| `session.store` |  | `session.store` |  | all |
| `session.title` | `title.ComponentConfig` | `session.title` |  | all |
| `session.title.llm` |  |  |  | all |
| `session.tools` | `tools.Config` |  |  | all |
| `session.upload` | `upload.ComponentConfig` | `session.upload` |  | all |
| `session.views` |  | `session.views` |  | all |
| `session.workdir` |  | `session.workdir`, `session.workdir.service` |  | all |
| `shellexec.ssh` | `remoteexec.Config` | `sandbox`, `shellexec` |  | all |
| `shellexec.tools-persistent` | `tools.PersistentConfig` |  |  | all |
| `skill.filesystem` | `fsprovider.Config` |  |  | all |
| `skill.harness-docs` |  |  |  | all |
| `skill.office` |  |  |  | all |
| `skill.registry` | `skill.Config` | `skill.registry` |  | all |
| `skill.tool` | `skilltool.Config` |  |  | all |
| `storage.attachments` | `builtin.AttachConfig` | `storage.attachments` |  | all |
| `storage.db` |  | `storage.db` |  | all |
| `storage.default-model` |  | `storage.default-model` |  | all |
| `storage.retention` | `builtin.RetentionConfig` | `storage.retention` |  | all |
| `storage.spill` | `builtin.SpillConfig` | `storage.spill` |  | all |
| `storage.spill.policy` | `builtin.SpillSeatConfig` |  |  | all |
| `subagent.acp` | `acp.Config` |  |  | all |
| `subagent.claude-code` | `claudecode.Config` |  |  | all |
| `subagent.codex` | `codex.Config` |  |  | all |
| `subagent.manager` | `subagent.Config` | `subagent.manager` |  | all |
| `subagent.sdk-child` | `sdkchild.Config` |  |  | all |
| `subagent.tools` | `subagenttools.Limits` |  |  | all |
| `team.board` | `team.Config` | `team.board` |  | all |
| `team.tools` | `struct {}` |  |  | all |
| `terminal.service` | `terminal.Config` | `world.terminal` |  | all |
| `title.all-prompts` |  |  |  | all |
| `tool.ask-user` | `struct {}` |  |  | all |
| `tool.goal` |  |  |  | all |
| `tool.inspect` |  |  |  | all |
| `tool.jobs` | `jobtools.Config` |  |  | all |
| `tool.lsp` | `lsptool.Config` |  |  | all |
| `tool.present` | `present.Config` |  |  | all |
| `tool.schedule` |  |  |  | all |
| `tool.subagent` | `subagenttools.Config` |  |  | all |
| `tool.todo` | `todo.Config` |  |  | all |
| `tool.web` | `webtools.Config` |  |  | all |
| `tools.endpoint` | `endpoint.Config` |  |  | all |
| `tools.prompt` | `prompt.Config` | `tools.prompt` |  | all |
| `tools.registry` |  | `tools` |  | all |
| `tools.repeat-guard` | `repeat.Config` | `tools.repeat-guard` |  | all |
| `translate.model` | `model.Config` |  |  | all |
| `translate.service` | `translate.Config` | `translate` |  | all |
| `translate.view` | `view.Config` |  |  | all |
| `translate.web` | `web.Config` |  |  | all |
| `ui.brand` | `brand.Config` | `ui.brand` |  | all |
| `ui.composer` |  | `ui.composer`, `host.routes.sessions.drafts`, `ui.complete` |  | all |
| `ui.dirpick` |  |  |  | all |
| `ui.docks` |  |  |  | all |
| `ui.files` |  |  |  | all |
| `ui.interaction` |  | `ui.interaction.answerer` |  | all |
| `ui.interaction.grants` |  |  |  | all |
| `ui.interaction.questions` |  | `human.question` |  | all |
| `ui.jobs` |  |  |  | all |
| `ui.keyhelp` |  |  |  | all |
| `ui.keys` |  | `ui.keys` |  | all |
| `ui.menu` |  | `ui.menu.registry` |  | all |
| `ui.nav` |  | `ui.nav` |  | all |
| `ui.openin` |  | `ui.openin.choice` |  | all |
| `ui.prefs` |  | `ui.prefs` |  | all |
| `ui.preset` |  |  |  | all |
| `ui.preview` |  |  |  | all |
| `ui.product` | `product.Config` | `product.service` |  | all |
| `ui.schedule` |  |  |  | all |
| `ui.sessionpanel` |  |  |  | all |
| `ui.settings` |  | `host.routes.settings.view` |  | all |
| `ui.setup` | `setup.Config` | `ui.setup` |  | all |
| `ui.shell` |  | `ui.shell` |  | all |
| `ui.side` |  | `ui.side` |  | all |
| `ui.subagents` |  |  |  | all |
| `ui.team` |  |  |  | all |
| `ui.term` |  |  |  | all |
| `ui.theme` | `theme.Config` | `ui.theme` |  | all |
| `ui.toolcard` |  |  |  | all |
| `ui.trajectory` |  |  |  | all |
| `ui.trajectory.values` | `values.Config` | `ui.trajectory.values` |  | all |
| `ui.transcript` | `transcript.Config` | `ui.transcript` |  | all |
| `ui.usage` |  |  |  | all |
| `ui.workflow-run` |  |  |  | all |
| `update.check` | `update.Config` | `update.Status` |  | all |
| `util.egress` | `egress.Config` | `egress` |  | all |
| `util.watch` | `watch.Options` | `watch` |  | all |
| `web.fetch.http` | `httpfetch.Config` |  |  | all |
| `web.service` | `web.Config` | `web` |  | all |
| `web.vendor.api` | `deepseekapi.Config` |  |  | all |
| `web.vendor.search` | `deepseeksearch.Config` |  |  | all |
| `wire.acp` |  | `human.interactions`, `human.approval` |  | all |
| `wire.sdk` | `sdkserver.Config` | `human.interactions`, `human.approval`, `human.command`, `schedule.activator` |  | all |
| `wire.stdio` | `stdio.Settings` | `wire.stdio` |  | all |
| `workflow.agent` | `struct {}` |  |  | all |
| `workflow.engine` | `engine.Config` | `workflow.engine` |  | all |
| `workflow.tools` | `tools.Config` |  |  | all |
| `x.autoreview` | `autoreview.Config` | `permission.reviewer` |  | all |
| `x.browser.cdp` | `browsercdp.Config` |  |  | all |
| `x.browser.mcp` | `browsermcp.Config` |  |  | all |
| `x.chatimport` | `chatimport.Config` | `x.chatimport` |  | all |
| `x.computer.mcp` | `computermcp.Config` |  |  | all |
| `x.feature-guide` | `featureguide.Config` |  |  | all |
| `x.forge.bind` | `bind.Config` | `forge.bind` |  | all |
| `x.forge.github` | `cli.Config` |  |  | all |
| `x.forge.gitlab` | `cli.Config` |  |  | all |
| `x.forge.registry` | `forge.Config` | `forge` |  | all |
| `x.forge.ui` | `forgeui.Config` |  |  | all |
| `x.hooks` | `hooks.Config` | `x.hooks` |  | all |
| `x.inspect.http` | `inspect.HTTPConfig` |  |  | all |
| `x.inspect.log` | `inspect.LogConfig` |  |  | all |
| `x.inspect.profile` | `profile.Config` |  |  | all |
| `x.inspect.tree` | `inspect.TreeConfig` |  |  | all |
| `x.oar` | `oar.Config` |  |  | all |
| `x.ralph` | `ralph.Config` |  |  | all |
| `x.recall.tools` | `recall.Config` |  |  | all |
| `x.session-share` | `sessionshare.Config` | `x.session-share` |  | all |
| `x.speech` | `core.Config` | `x.speech` |  | all |
| `x.speech.command` | `command.Config` |  |  | all |
| `x.speech.remote` | `remote.Config` |  |  | all |
| `x.stats` | `struct {}` |  |  | all |
| `x.terminal.tools` | `termtools.Config` |  |  | all |
| `x.timeline.reports` | `report.Config` |  |  | all |
| `x.timeline.tree` | `timeline.Config` | `timeline` |  | all |
| `x.timeline.ui` |  |  |  | all |
| `x.voice-input` | `voiceinput.Config` |  |  | all |
| `x.webhook` | `webhook.Config` | `x.webhook`, `x.webhook.ingress` |  | all |
| `x.webhook.github` | `github.Config` |  |  | all |
| `x.worktree.service` | `worktree.Config` | `x.worktree.service` |  | all |
| `x.worktree.tools` |  |  |  | all |

# DH-S-25 evidence

Closure status: open

Evidence record of impl.md DH-S-25 for story `harness:DSH-M4`, implementation-plan Stage 2.8 (Skills and
Skill Catalogue, steps 25.6 to 25.8). The work is on branch
`ws/harness-DSH-M4/phase-core-session-and-context-parity-stage-skills-and-skill-catalogue` and is not
merged. H-6's closing check (25.8: `completions/skill` answers from the catalogue, on a real `dsh web`
over loopback) passes, so this record marks H-6 closed. DH-S-25 stays open (`stage-status` in
`test/harness/acceptance-index.yaml`) while the failing checks listed under open items, owned by other stages, keep its full gate red. This record does not mark
DH-S-24 built: that stage has its own open items.

## Steps

| Step | Deliverable | State | Notes |
| --- | --- | --- | --- |
| 25.6 | DH-D-CONTEXT-8 (C106) | built | `context/skill` registry (class precedence project > custom > user > plugin > embedded, shadow report, provider deadline, last-good on a failed or partial listing, in root order within one provider); `skill/fsprovider` (`.dsh/skills`, `.agents/skills`, custom, `~/.dsh/skills`, `~/.agents/skills`; fenced, one level, 1 MiB); empty Office (H-11) and plugin (H-12) seams; boot `skill.registry`, `skill.filesystem`, `skill.office` top-level in `base.yml` |
| 25.7 | DH-D-CONTEXT-9 (C107) | built | `context/skill/tool`: the skill-catalog contributor (name, source class, capped description and `whenToUse`; skipped invalid definitions named; incomplete discovery stated, also with no entry; a change is a delta -- added, changed, removed -- when shorter and a whole list is on the surface, else the whole list; an entry's source is part of its digest; republished whole when compaction shadows the list) and the `skill` tool (`<skill_content>` naming class, provider, path and digest; too-large, not-found, not-model-invocable, invalid-name refusals); the skill-invocation contributor (a structured reference in the message's source data, or a first-token `/name` that no command visible to the invoking agent claims -- looked up in that agent's scope and the scopes enclosing it; `skill.ByUser`; the same `<skill_content>` renderer, placed directly after the user's message); loaded-skill tracking (the digest recorded by either load path, read from the surface; a later change of that body announced once, without the body, history unchanged); boot `skill.tool`, a child of the standard preset |
| 25.8 | close H-6 | built | `host/routes/sessions`: `completions/skill?q=` answers the catalogue's user-invocable winners at the session's working directory whose name starts with the prefix, each with its source class (`data-source`), without the not-available-yet notice; the placeholder `Commands.Completions` is removed |

## Results

Recorded at source commit `e5bafbd5` (branch HEAD, which contains `origin/main` at `a24998f7`), re-run
after the merge of `origin/main`. Earlier results recorded before that merge are superseded by this table.

| Check | Command | Result |
| --- | --- | --- |
| DH-T-CONTEXT-19, -20, stage scenario 1 | `go -C src/harness test -race ./internal/context/skill/...` | ok |
| DH-T-CONTEXT-21, -22, scenario "Model loads a skill by tool" | `go -C src/harness test -race ./internal/context/skill/tool/` | ok |
| shipped web tree mounts the catalogue | `go -C src/harness test -run TestShippedTreeMountsTheSkillCatalogue ./internal/boot/` | ok |
| release core composition (whole package) | `go -C src/harness test ./internal/boot/` (includes TestReleaseCoreCompositionCarriesC3Members) | ok |
| standard preset tools include `skill` | `go -C src/harness test ./internal/boot/agentpreset/...` | ok |
| catalogue golden | `go -C src/harness test -run 'TestCatalogListsComponentsByName|TestStaleCatalogueFails' ./internal/boot/catalog/` | ok |
| catalogue package (whole) | `go -C src/harness test ./internal/boot/catalog/` | FAIL: TestSourceRules only (see open items); every other test passes |
| catalogue deltas, source change, compaction, failure notice | `go -C src/harness test -race -run 'TestCatalogue' ./internal/context/skill/tool/` | ok |
| command precedence in the invoking agent's scope (two agents in one preset scope, real command registry) | `go -C src/harness test -race -run TestSkillInvocationHonoursTheInvokingAgentsCommands ./internal/boot/builtin/` | ok |
| user invocation, command precedence, change notice once | `go -C src/harness test -race -run 'TestUserInvokes|TestLoadedSkill' ./internal/context/skill/tool/` | ok |
| H-6: completions from the catalogue, at the current working directory | `go -C src/harness test -race -run 'TestCompletions|TestSkillCompletionsFollow' ./internal/host/routes/sessions/` | ok |
| DH-S-19 completions E2E, skill completions from the catalogue | `go -C src/harness test -tags e2e ./test/e2e/harness-DSH-M3 -run '^TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_session_routes$'` | ok |
| H-6: real `dsh web` over loopback, `completions/skill?q=re` | `go -C src/harness test -tags scenario -run TestSkillCompletionsOverLoopback ./internal/testkit/scenarios/` | ok |

## Open items

- The structured reference shape (`{"skills": [...]}` in the user message's source data) is this stage's;
  the composer that writes it is H-8 (41.10). Loaded-skill tracking reads the surface: a load that a
  compaction shadowed is no longer tracked.
- `skill.tool` is listed in `bundles/optional.yml` like `tool.jobs`: the standard preset's children mount
  once the shipped presets layer lands.
- Filesystem watches are not built: listings refresh after 2 s instead.
- Failing on `main` and unchanged by this stage (re-run at `e5bafbd5`; this branch adds no new failure):
  `host/routes/sessions` TestRouteAllowsFiltersMenuItems, `boot/profile` TestBuiltinProfilesCompose (ui.menu,
  wire.acp declarations), `boot/builtin` TestReleaseStorage6Seed (invalid `pixel.png` fixture), `boot/catalog`
  TestSourceRules (`internal/release/pywheel/cmd/pywheel/main.go` uses `os.Exit` outside `cmd/dsh`; that file
  arrives from `main` in `1bc217c8`, #458, and this branch does not touch it).

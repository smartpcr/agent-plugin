# DH-S-25 evidence

Closure status: open

Evidence record of impl.md DH-S-25 for story `harness:DSH-M4`, implementation-plan Stage 2.8 (Skills and
Skill Catalogue, steps 25.6 to 25.8). The work is on branch
`ws/harness-DSH-M4/phase-core-session-and-context-parity-stage-skills-and-skill-catalogue` and is not
merged. DH-S-25 stays open, and H-6 stays open in `test/harness/acceptance-index.yaml`, until 25.8 is
built and its checks pass. This record does not mark DH-S-24 built: that stage has its own open items.

## Steps

| Step | Deliverable | State | Notes |
| --- | --- | --- | --- |
| 25.6 | DH-D-CONTEXT-8 (C106) | built | `context/skill` registry (class precedence project > custom > user > plugin > embedded, shadow report, provider deadline, last-good on a failed or partial listing, in root order within one provider); `skill/fsprovider` (`.dsh/skills`, `.agents/skills`, custom, `~/.dsh/skills`, `~/.agents/skills`; fenced, one level, 1 MiB); empty Office (H-11) and plugin (H-12) seams; boot `skill.registry`, `skill.filesystem`, `skill.office` top-level in `base.yml` |
| 25.7 | DH-D-CONTEXT-9 (C107) | built | `context/skill/tool`: the skill-catalog contributor (whole list, republished on a digest change or when compaction shadows it) and the `skill` tool (`<skill_content>` naming class, provider, path and digest; too-large, not-found, not-model-invocable, invalid-name refusals); boot `skill.tool`, a child of the standard preset |
| 25.8 | close H-6 | open | `completions/skill` still answers the held-open placeholder (`host/conversation/conversation.go`, `host/routes/sessions/routes.go`); the `dsh web` loopback scenario is not written |

## Results

| Check | Command | Result |
| --- | --- | --- |
| DH-T-CONTEXT-19, -20, stage scenario 1 | `go -C src/harness test -race ./internal/context/skill/...` | ok |
| DH-T-CONTEXT-21, -22, scenario "Model loads a skill by tool" | `go -C src/harness test -race ./internal/context/skill/tool/` | ok |
| shipped web tree mounts the catalogue | `go -C src/harness test -run TestShippedTreeMountsTheSkillCatalogue ./internal/boot/` | ok |
| standard preset tools include `skill` | `go -C src/harness test ./internal/boot/agentpreset/...` | ok |
| catalogue golden | `go -C src/harness test ./internal/boot/catalog/` | ok |

## Open items

- 25.8: `completions/skill` from the catalogue (prefix match, source class), the held-open assertions in
  `conversation_test.go` and `routes_test.go` replaced, and a real `dsh web` loopback test.
- `skill.tool` is listed in `bundles/optional.yml` like `tool.jobs`: the standard preset's children mount
  once the shipped presets layer lands.
- Not built in this stage: the user's `/name` invocation contributor (`skill-invocation`), the
  `skills.loaded` fold, filesystem watches (listings refresh after 2 s instead).
- Failing on `main` and unchanged by this stage: `boot/profile` TestBuiltinProfilesCompose (ui.menu,
  wire.acp declarations), `boot/builtin` TestReleaseStorage6Seed (invalid `pixel.png` fixture).

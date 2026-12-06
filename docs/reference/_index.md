---
title: Reference
weight: 30
---

# Reference

The catalogues below are generated from the registries of the built `dsh` binary by
`go -C src/harness generate ./tools/catalog`; a gate test regenerates them and fails on any
difference, so they always describe the code they ship with.

- [Tools](tools.md): every model-facing tool the shipped presets mount.
- [Events](events.md): every durable event type and its version.
- [Configuration](configuration.md): the configuration of every component.
- [Services](services.md): the services the components provide.
- [Commands](commands.md): the command line.
- [Persisted types](persisted-types.md): the stored shapes and their fingerprints.

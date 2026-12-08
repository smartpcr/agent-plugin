# Writing a dsh plugin

A plugin is a directory with a `dsh-plugin.json` manifest at its root and a
program in a language already on this machine. The harness downloads nothing and
runs nothing from the directory except the manifest's `run` command.

## The manifest

```json
{
  "manifest": 1,
  "name": "my-plugin",
  "version": "0.1.0",
  "title": "My plugin",
  "protocol": "plugin",
  "protocolVersions": [1],
  "run": { "command": "./my-plugin", "args": [] },
  "capabilities": [
    { "name": "tools.offer", "reason": "Offers the tools this plugin is for." }
  ]
}
```

- `name` is the plugin id: lower case, 2 to 32 characters, `[a-z][a-z0-9-]`.
- `run.command` is a program name on `PATH` or a path starting `./` inside the
  directory. It is an argument list, never a shell string.
- `protocol` is `plugin` (JSON-RPC lines on standard input and output) or `mcp`.

## Capabilities an attached plugin may hold

`tools.offer`, `tools.call` (exact tool names), `session.events.read` (exact
event types, its own session only), `session.records.write` (its own session
only) and `net.outbound`. `skills.provide` and `credential.use` are refused for
an attached plugin.

## The protocol, version 1

The host sends `initialize`; the plugin answers with the version it chose and
its name and version, which must equal the manifest's. The host then sends
`initialized` and lists the tools with `tools/list`. A tool call arrives as
`tools/call` and is answered with `{content, isError}`. Answer `ping` and
`shutdown`; exit when standard input closes.

## Trying it

1. Write the directory, then call `plugin_manager` with `action=inspect` and its
   absolute `dir`. Fix every problem the report names.
2. Call `plugin_manager` with `action=attach` and the same `dir`. An owner is
   asked once to consent to the digest, the command and the capabilities. After
   a yes the plugin runs from an approved copy, in this session only; its tools
   are named `plugin__<id>__<tool>`.
3. A later edit of the directory is not followed: `detach` and `attach` again.
4. `detach` ends it. A resumed session does not restore it.

Making a plugin durable for every session is the owner's action
(`dsh plugin add` or the plugins page); no tool call can do it, and no tool call
changes the profile.

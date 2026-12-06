---
title: Safety
weight: 20
---

# Safety

**The harness is unaudited.** It has had no independent security review. Its
sandbox, approval prompts and permission controls reduce risk and do not guarantee
isolation, and a command the model runs under full access acts as you.

This statement is also in the [operator guide](operator/guide.md#first-start). The
program does not print it yet: `dsh sandbox status` reports the confinement state,
the backend in use, the missing and exposed effects, the peer rule and each
backend's availability, and nothing more. DH-ADR-SANDBOX-11 asks for the statement in
that output as well; step 47.7 of the M4 plan adds it. The statement stays until a
reviewer who did not write the code has examined the owner boundary, the sandbox
backends, the tool command line and the plugin protocol of a released binary, and
each finding is fixed or recorded as a known limit.

## What each control does

- **Sandbox.** Commands the model runs are started under the session's sandbox
  mode: `read-only`, `workspace-write` (the default: writes only under the
  workspace) or `danger-full-access` (no confinement). Confinement uses bubblewrap
  or Landlock on Linux, Seatbelt on macOS and a restricted token on Windows.
  `dsh sandbox status` prints Full, Partial or Unconfined for this machine, and the
  [runtime prerequisites](operator/guide.md#runtime-prerequisites) say what to
  install for each.
- **Approvals.** A tool call that the session's policy does not allow waits for
  your approval in the browser. When the sandbox denies an action, the model may
  retry that one call with a wider mode and a justification; you decide, and only
  that call is widened.
- **Owner sign-in.** The link `dsh web` prints signs one browser in as the owner.
  The host listens on loopback unless you bind it elsewhere; the **About** page shows
  the address and the peer rule.
- **Secrets.** Stored secrets are kept in one encrypted file in the harness home
  (`secrets/store.json`, AES-256-GCM). By default its key is an item in the
  operating system's keychain (Windows Credential Manager, the Linux Secret
  Service), so a copy of the home alone yields only ciphertext. Where no keychain
  works, and always on macOS in this release, the key is an owner-only file beside
  the store (`secrets/store.key`), and whoever can read that file can read the
  secrets. A reference the store lacks, such as `secret://deepseek/api-key`, falls
  back to the environment variable named after it (`DEEPSEEK_API_KEY`).
- **Plugins.** A plugin runs the code its author wrote. `dsh --safe web` starts
  with optional bundles and plugins off.

## What they do not do

- They do not make a repository, a web page or a document you open trustworthy:
  content the model reads can steer what it asks to run.
- Under `danger-full-access`, or where `dsh sandbox status` reports Unconfined, a
  command can read and change whatever your user account can.
- A plugin, an MCP server or a language server you install runs with the rights
  you give it.

Point `dsh` at untrusted content only in a disposable environment, such as a
container or a virtual machine with nothing of value in it.

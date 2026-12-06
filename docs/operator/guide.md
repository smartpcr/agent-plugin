---
title: Operator guide
weight: 10
---

# Operator guide

`dsh` is one program. It runs the agent host on your machine and serves its user
interface to your browser. This guide covers installing, starting, upgrading and
uninstalling it, what to install for each capability, and what replaced each duty
of the desktop application. Every `dsh` command line here is in the
[command catalogue](../reference/commands.md).

Read the [safety page](../safety.md) before you point `dsh` at a repository or
content you do not trust.

## Install

1. Download the release archive for your system and unpack it.
2. Put the `dsh` binary (`dsh.exe` on Windows) in a folder on your `PATH`.
3. Check it:

   ```
   dsh version
   ```

There is no installer and no desktop application. Install the
[runtime prerequisites](#runtime-prerequisites) for the capabilities you want;
none of them is needed to start.

## First start

```
dsh web
```

The host starts, prints `dsh: open <link>` and opens that link in your browser.
The link signs this browser in as the owner. While no model can be called, the
setup page asks for one model provider, its API key and a model. A route through an
official client you signed in to yourself, such as Claude Code (the `llm.claude-code`
route), needs no key: it can call its models as soon as it is configured, and setup
does not ask. `dsh` never asks you to sign in to a model vendor. Model requests stay
off until you turn them on under **Settings > Data sharing**. **Set up later** opens
the product without a model. Later starts open the session view directly.

**The harness is unaudited.** It has had no independent security review. Its
sandbox, approval prompts and permission controls reduce risk and do not guarantee
isolation, and a command the model runs under full access acts as you. The
[safety page](../safety.md) says what each control does.

Check how commands are confined on this machine before the first task; it prints
Full, Partial or Unconfined:

```
dsh sandbox status
```

The sessions, settings and stored secrets live in the harness home: `~/.dsh`, or
`$DSH_HOME`, or the folder you name with `--home`:

```
dsh --home /srv/dsh web
```

To start with optional bundles and plugins off, put `--safe` before `web`:

```
dsh --safe web
```

`dsh status` lists the hosts running on this home. Closing every browser tab stops
nothing; run `dsh web` again to get back. To stop the host, use **Stop the host**
on **About**, or press Ctrl+C in its terminal. After an unclean exit, `dsh crash`
prints the path of the crash report. To start `dsh` at login, see
[Running under a service manager](../guide/service-manager.md).

## Upgrade

`dsh` does not update itself.

1. Stop the host, and check that `dsh status` lists none.
2. Replace the `dsh` binary with the one from the new release archive.
3. Check the new version with `dsh version`.
4. Start it again with `dsh web`.

The upgrade keeps the harness home: the new binary opens the same sessions,
settings and stored secrets. To keep a copy of a session first, export it:

```
dsh session export 01J9Z3K7Q8 --out s.dshx.gz
```

After the upgrade, `dsh store check` checks the session store of the home.

## Uninstall

The program goes; the harness home stays.

1. Stop the host, and check that `dsh status` lists none.
2. On Windows, if you granted folders to the sandbox with `dsh sandbox prepare`,
   undo those grants first:

   ```
   dsh sandbox cleanup
   ```

3. If you set `dsh` up under a service manager, remove that service.
4. Delete the `dsh` binary.

Uninstalling does not delete the harness home (`~/.dsh`, `$DSH_HOME` or your
`--home` folder). Your sessions, settings and stored secrets stay there, and a later
install uses them again. The stored secrets are encrypted; when their key is in the
operating system's keychain, that keychain item stays too, and the secrets open only
on this machine and user account. Delete that folder yourself if you want them gone.

## Runtime prerequisites

`dsh` starts without any of these. A feature whose prerequisite is missing reports
itself unavailable; the rest of `dsh` keeps working.

| Install | For |
|---|---|
| One authenticated model route: a model provider's API key, entered at setup or held in the secret store, or an official client you signed in to yourself, such as Claude Code | Every turn against a real model |
| A local file system that supports SQLite's write-ahead log | The harness home |
| Linux: bubblewrap (`bwrap`), or a kernel with Landlock | Confined commands on Linux |
| Linux: a user service manager that grants a delegated scope (`systemd --user`), or a writable control group | Ending a command's whole process tree exactly |
| macOS: the system's Seatbelt tool (`sandbox-exec`) | Confined commands on macOS |
| Windows: the right to create a restricted token | Confined commands on Windows |
| Git | The changed files of a turn; worktrees |
| PowerShell 7 (`pwsh`) on Windows; `bash` elsewhere | The `pwsh` and `bash` shell tools |
| LibreOffice | Office tools and office previews |
| A current browser | The web UI |
| The operating system's keychain (otherwise an owner-only key file in the home) | Keeping the key of the encrypted secret store out of the harness home |
| An SSH host you control | The remote world |
| MCP servers and language servers you install | MCP tools and code navigation |

## What replaced the desktop application

`dsh web` and your browser replace the desktop application. The full, checked list
is the duty table of `docs/harness/areas/app-web.md` §6.4; see also
[Coming from the desktop application](../guide/coming-from-desktop.md).

| The desktop application's duty | Now |
|---|---|
| Open the application | `dsh web` opens a browser tab signed in as the owner |
| Keep running in the tray | The host runs in its terminal; close tabs freely and run `dsh web` to reopen |
| Ask about running work on quit | **Stop the host** lists running commands, agents, queued messages, jobs and armed schedules first; Ctrl+C also stops it |
| Welcome window with an API key form | The setup page on first start; **Set up later** works the same |
| Desktop notifications | **Settings > General > This browser** allows notifications for approvals, questions and finished replies |
| Installer or disk image | Unpack one binary onto `PATH`; deleting it uninstalls |
| In-application update | Not offered; replace the binary and restart ([Upgrade](#upgrade)) |
| Native folder and save dialogs | The host's directory browser and your browser's downloads |
| Fatal-error dialog with recovery actions | A terminal message, a crash report (`dsh crash`) and `dsh --safe web` |
| Start at login | A service manager: [Running under a service manager](../guide/service-manager.md) |
| A window of its own | Install the page as an app where your browser offers it |
| `dsh://open` links, embedded browser pane, vendor account pages, dragging files out | Dropped: bookmarks, links that open in your browser, and downloads |

The desktop application and `dsh` keep separate homes; sessions are not moved.

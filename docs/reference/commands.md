---
title: Commands
---

# Commands

Generated from the command tree (`dsh catalog commands`) by `go -C src/harness generate ./tools/catalog`. Do not edit by hand.

## dsh

```text
Usage: dsh [options] [profile|command...]

The DeepSeek harness: launch a profile or run a fixed command.

Launcher options come before the profile or command name. Every word after a
profile name, or after --profile <name>, belongs to the profile's app, --help included.

Commands:
  help        Show the help of a command or a profile
  version     Print the version of this build
  update      Replace this program with a newer signed release
  catalog     Print the generated catalogs of this build
  completion  Print a shell completion script
  secret      Manage the stored secrets
  sandbox     Show how commands are confined on this machine
  ssh         Install and inspect the remote helper of the ssh world
  tool        Call a tool from a script through the tool endpoint
  plugin      Manage a profile's entries and local plugins
  session     List, show, export, import and delete the sessions of the home
  store       Check and rebuild the session store of the home
  import      Import sessions written by another program
  config      Preview and check the composed configuration
  status      Print the hosts running on this home
  crash       Print the path of the newest crash report

Profiles:
  web          Start the host and open the web UI
  headless     Run one task without a UI and print the answer
  sdk          Serve the SDK protocol on standard input and output
  sdk-minimal  Serve the SDK protocol with the minimal agent preset
  acp          Serve the Agent Client Protocol on standard input and output

Options:
      --home <dir>      Harness home (default $DSH_HOME, then ~/.dsh)
      --profile <name>  Profile to launch; every later word goes to its app
      --layer <file>    Add a config layer above the user layer (repeatable)
      --safe            Start with optional bundles and plugins off
  -V, --version         Print the version and exit
  -h, --help            Show this help

Examples:
  dsh web
      Start the host and open the web UI
  dsh --home ./h --layer extra.yml headless "run the tests" --json
  dsh --profile sdk
      How programs start the SDK protocol
```

## dsh help

```text
Usage: dsh help [options] [command...]

Show the help of a command or a profile

With --all, prints the published command surface instead: every command with
its usage, options, arguments and admin class (--json for the machine form).

Arguments:
  command  A command path or a profile name

Options:
      --all   Print every command of the published surface
      --json  Print the result as one JSON value
  -h, --help  Show this help

Examples:
  dsh help catalog commands
  dsh help --all --json
```

## dsh version

```text
Usage: dsh version [options]

Print the version of this build

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help
```

## dsh update

```text
Usage: dsh update [options]

Replace this program with a newer signed release

Names the release feed before connecting, verifies the manifest's signature and
the archive's signed digest, refuses a program file it does not own, and swaps the
one file; a running host keeps its program until it is restarted. Asks on a
terminal unless --yes. A build without an update key has no update source.

Options:
      --check                     Only report whether a newer release exists
      --channel <stable|nightly>  Release channel to read; changing it never installs an older release (default stable)
      --yes                       Replace the program without asking
      --json                      Print the result as one JSON value
  -h, --help                      Show this help

Examples:
  dsh update --check
  dsh update --yes
  dsh update --channel nightly --check
```

## dsh catalog

```text
Usage: dsh catalog [options] <command>...

Print the generated catalogs of this build

Commands:
  commands  Print the command reference

Options:
  -h, --help  Show this help
```

## dsh catalog commands

```text
Usage: dsh catalog commands [options]

Print the command reference

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help

Examples:
  dsh catalog commands > reference.md
```

## dsh completion

```text
Usage: dsh completion [options] <shell>

Print a shell completion script

Arguments:
  shell  bash, zsh, fish, powershell

Options:
  -h, --help  Show this help

Examples:
  dsh completion bash > /etc/bash_completion.d/dsh
  dsh completion powershell | Out-String | Invoke-Expression
```

## dsh secret

```text
Usage: dsh secret [options] <command>...

Manage the stored secrets

Commands:
  set  Store a secret read from standard input

Options:
  -h, --help  Show this help
```

## dsh secret set

```text
Usage: dsh secret set [options] <name>

Store a secret read from standard input

The value is read from standard input, without one trailing line end; it is
never an argument and never printed. <name> is OWNER_NAME or secret://owner/name.

Arguments:
  name  The secret's name, such as DEEPSEEK_API_KEY

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help

Examples:
  printf %s "$KEY" | dsh secret set DEEPSEEK_API_KEY
  Get-Content key.txt | dsh secret set secret://deepseek/api-key
```

## dsh sandbox

```text
Usage: dsh sandbox [options] <command>...

Show how commands are confined on this machine

Commands:
  status   Print the confinement a command gets now
  prepare  Grant directories to the Windows sandbox, with consent
  grants   List the journalled access-list grants
  cleanup  Undo every journalled access-list grant

Options:
  -h, --help  Show this help
```

## dsh sandbox status

```text
Usage: dsh sandbox status [options]

Print the confinement a command gets now

Probes the sandbox backends and prints Full, Partial or Unconfined, the
backend, the effects it does not govern and the exposures. Writes nothing to the home.

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help
```

## dsh sandbox prepare

```text
Usage: dsh sandbox prepare [options] <dir>...

Grant directories to the Windows sandbox, with consent

Checks each <dir> (an NTFS or ReFS directory, not a volume root, whose access
list you may change), asks on the terminal, then journals and grants it to the
restricted token. Without a terminal the grant needs --yes; nothing is changed
otherwise (sandbox/consent-denied).

Arguments:
  dir  A directory commands may write

Options:
      --yes   Consent to the grants without being asked
      --json  Print the result as one JSON value
  -h, --help  Show this help

Examples:
  dsh sandbox prepare C:\src\project
  dsh sandbox prepare --yes C:\src\project C:\scratch
```

## dsh sandbox grants

```text
Usage: dsh sandbox grants [options]

List the journalled access-list grants

Prints every row of the grant journal: its state (intent or applied), owner,
SID and directory. Changes no access list.

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help
```

## dsh sandbox cleanup

```text
Usage: dsh sandbox cleanup [options]

Undo every journalled access-list grant

Replays the grant journal newest first: removes each grant's entries, puts the
original label back unless another grant needs Low, and deletes the row. A row
still being granted by a live process, or one that cannot be undone, stays and
is named; the command then fails.

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help
```

## dsh ssh

```text
Usage: dsh ssh [options] <command>...

Install and inspect the remote helper of the ssh world

Commands:
  install   Install the dsh helper on an ssh host and record a receipt
  check     Connect to an installed helper and report it and its lost instances
  receipts  List the recorded helper installs

Options:
  -h, --help  Show this help
```

## dsh ssh install

```text
Usage: dsh ssh install [options] <host>

Install the dsh helper on an ssh host and record a receipt

Runs the OpenSSH client in batch mode with strict host-key checking, so <host>
must already be in known_hosts. Checks the remote is Linux or macOS, uploads the
helper to a staging file, verifies its SHA-256, moves it to --path and records
the host, path and digest in the home. Later connections require that digest.

Arguments:
  host  An ssh destination, usually a Host alias

Options:
      --path <path>    The helper's absolute path on the host
      --binary <file>  The dsh build for the host's platform; this binary when the platforms match
      --ssh <program>  The OpenSSH client to run (default ssh)
      --json           Print the result as one JSON value
  -h, --help           Show this help

Examples:
  dsh ssh install --path /home/me/.dsh/bin/dsh scratch
```

## dsh ssh check

```text
Usage: dsh ssh check [options] <host>

Connect to an installed helper and report it and its lost instances

Opens the ssh world of <host> pinned to its install receipt: the helper path and
SHA-256 come from the receipt, and a helper that announces another digest is
refused (ssh/helper-mismatch). Reports the cleanup receipts of earlier helper
instances this home lost on that host, then acknowledges them.

Arguments:
  host  An ssh destination with an install receipt

Options:
      --ssh <program>  The OpenSSH client to run (default ssh)
      --json           Print the result as one JSON value
  -h, --help           Show this help

Examples:
  dsh ssh check scratch
```

## dsh ssh receipts

```text
Usage: dsh ssh receipts [options]

List the recorded helper installs

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help
```

## dsh tool

```text
Usage: dsh tool [options] <command>...

Call a tool from a script through the tool endpoint

Commands:
  call      Call one tool and print its result
  list      List the tools a script may call
  describe  Print one tool's description and input schema
  pick      Print one value of a JSON document

Options:
  -h, --help  Show this help
```

## dsh tool call

```text
Usage: dsh tool call [options] <name>

Call one tool and print its result

Builds the argument object from --args, --args-file or --args - (standard
input), then each --arg in order: field=value is a string, field:=json a typed
value. Prints the result's JSON value, or --text, --envelope or --pick.
Statuses: 0 ok, 1 the tool failed, 3 denied (do not retry), 4 unavailable,
5 invalid call, 6 busy, 7 limit, 8 cancelled. Works only inside a script a hosting tool started in this turn: it reads
DSH_TOOL_ENDPOINT and DSH_TOOL_TOKEN and exits 4 without them.

Arguments:
  name  The tool's name

Options:
      --args <json>          The argument document; - reads standard input
      --args-file <file>     Read the argument document from a file
      --arg <field=value>    Set one field: field=value (a string) or field:=json (repeatable)
      --text                 Print the text the model would read
      --envelope             Print the whole reply
      --pick <json-pointer>  Print one value of the result; a string prints raw
      --lines                With --pick: print an array one element per line
      --attach               Ask for the result's images; this endpoint refuses it (status 5)
  -h, --help                 Show this help

Examples:
  dsh tool call read_file --arg path=a.txt --pick /text
  dsh tool call grep --arg pattern=TODO --arg limit:=20
```

## dsh tool list

```text
Usage: dsh tool list [options]

List the tools a script may call

Works only inside a script a hosting tool started in this turn: it reads
DSH_TOOL_ENDPOINT and DSH_TOOL_TOKEN and exits 4 without them.

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help
```

## dsh tool describe

```text
Usage: dsh tool describe [options] <name>

Print one tool's description and input schema

Works only inside a script a hosting tool started in this turn: it reads
DSH_TOOL_ENDPOINT and DSH_TOOL_TOKEN and exits 4 without them.

Arguments:
  name  The tool's name

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help
```

## dsh tool pick

```text
Usage: dsh tool pick [options] <json-pointer>

Print one value of a JSON document

Reads one JSON document from --file or standard input and prints the value
at the JSON pointer (RFC 6901); a string prints raw. Exits 5 when there is no
such value or the input is not JSON.

Arguments:
  json-pointer  The value to print, such as /items/0

Options:
      --file <path>  Read the document from a file
      --lines        Print an array one element per line
  -h, --help         Show this help

Examples:
  dsh tool pick /phase --file "$DSH_WORKFLOW_ARGS"
```

## dsh plugin

```text
Usage: dsh plugin [options] <command>...

Manage a profile's entries and local plugins

Commands:
  list     List a profile's entries and plugins
  inspect  Show what a plugin directory is and asks for
  add      Install a local plugin into a profile
  enable   Enable an entry or group
  disable  Disable an entry or group
  restart  Restart a plugin with a fresh restart budget
  remove   Remove an entry from a profile
  grant    Approve grants or a replaced plugin directory
  revoke   Withdraw grants from a plugin entry
  purge    Delete a removed plugin's approved copy and state

Options:
  -h, --help  Show this help
```

## dsh plugin list

```text
Usage: dsh plugin list [options]

List a profile's entries and plugins

Prints every entry of the profile's composed tree with its state, the layer
that holds it and whether it is protected. While every running host of the
profile is a --safe launch its plugins show as off (safe launch); while only
some are, as mixed, naming the safe launches. Writes nothing.

Options:
      --profile <name>  The profile whose layer is changed or read
      --json            Print the result as one JSON value
  -h, --help            Show this help

Examples:
  dsh plugin list --profile headless
```

## dsh plugin inspect

```text
Usage: dsh plugin inspect [options] <dir>

Show what a plugin directory is and asks for

Reads the directory's manifest and files and prints its name, version, digest
and requested capabilities, or every problem. Runs no code, writes nothing.

Arguments:
  dir  The plugin directory

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help

Examples:
  dsh plugin inspect ./hello
```

## dsh plugin add

```text
Usage: dsh plugin add [options] <dir>

Install a local plugin into a profile

Inspects <dir>, refuses it if its digest is not --digest (the one inspect
printed) or a --grant names a capability the manifest does not request, makes
the approved copy under the home, then writes one plugins:<name> entry.

Arguments:
  dir  The plugin directory

Options:
      --profile <name>       The profile whose layer is changed or read
      --digest <sha256:...>  The digest dsh plugin inspect printed
      --grant <capability>   A requested capability to grant, as requested (repeatable)
      --accept-unenforced    Accept grants this machine's sandbox cannot enforce
      --json                 Print the result as one JSON value
  -h, --help                 Show this help

Examples:
  dsh plugin add --profile headless --digest sha256:... --grant tools.offer ./hello
```

## dsh plugin enable

```text
Usage: dsh plugin enable [options] <id>

Enable an entry or group

Writes disabled: false for <id> in the profile layer.

Arguments:
  id  The entry's tree id, such as plugins:hello

Options:
      --profile <name>  The profile whose layer is changed or read
      --json            Print the result as one JSON value
  -h, --help            Show this help

Examples:
  dsh plugin enable --profile headless plugins:hello
```

## dsh plugin disable

```text
Usage: dsh plugin disable [options] <id>

Disable an entry or group

Writes disabled: true for <id>; a required or management entry, or a group
holding one, is refused.

Arguments:
  id  The entry's tree id, such as plugins:hello

Options:
      --profile <name>  The profile whose layer is changed or read
      --json            Print the result as one JSON value
  -h, --help            Show this help

Examples:
  dsh plugin disable --profile headless plugins:hello
```

## dsh plugin restart

```text
Usage: dsh plugin restart [options] <id>

Restart a plugin with a fresh restart budget

Bumps the generation of the plugin entry <id>'s grant record in one write; a
host running the profile reloads the entry on its next reload, stopping the
plugin's process and starting a fresh one.

Arguments:
  id  The entry's tree id, such as plugins:hello

Options:
      --profile <name>  The profile whose layer is changed or read
      --json            Print the result as one JSON value
  -h, --help            Show this help

Examples:
  dsh plugin restart --profile headless plugins:hello
```

## dsh plugin remove

```text
Usage: dsh plugin remove [options] <id>

Remove an entry from a profile

Removes <id> from the profile layer; with --purge the plugin's approved copy
and state go too, refused while a running host owns them. The plugin's own
directory is never changed.

Arguments:
  id  The entry's tree id, such as plugins:hello

Options:
      --profile <name>  The profile whose layer is changed or read
      --purge           Also delete the approved copy and state
      --json            Print the result as one JSON value
  -h, --help            Show this help

Examples:
  dsh plugin remove --profile headless plugins:hello
```

## dsh plugin grant

```text
Usage: dsh plugin grant [options] <id>

Approve grants or a replaced plugin directory

Checks each --grant against the manifest at --digest and writes the entry's
widened grant record. A --digest other than the recorded one is the
replacement approval: the entry's directory must be at that digest (the one
dsh plugin inspect printed), its approved copy is made, and the entry runs it
once it restarts.

Arguments:
  id  The entry's tree id, such as plugins:hello

Options:
      --profile <name>       The profile whose layer is changed or read
      --digest <sha256:...>  The digest dsh plugin inspect printed
      --grant <capability>   A requested capability to grant, as requested (repeatable)
      --json                 Print the result as one JSON value
  -h, --help                 Show this help

Examples:
  dsh plugin grant --profile headless plugins:hello
```

## dsh plugin revoke

```text
Usage: dsh plugin revoke [options] <id>

Withdraw grants from a plugin entry

Removes each --grant from the entry's grant record, with the credential
mapping a withdrawn credential.use carried; the entry restarts without it.

Arguments:
  id  The entry's tree id, such as plugins:hello

Options:
      --profile <name>      The profile whose layer is changed or read
      --grant <capability>  A granted capability to withdraw (repeatable)
      --json                Print the result as one JSON value
  -h, --help                Show this help

Examples:
  dsh plugin revoke --profile headless plugins:hello
```

## dsh plugin purge

```text
Usage: dsh plugin purge [options] <name>

Delete a removed plugin's approved copy and state

Deletes what a removed plugin left under the home, such as after a
remove --purge a running host refused. Refused while the profile installs the
plugin or any host runs it. Writes no config.

Arguments:
  name  The plugin's name

Options:
      --profile <name>  The profile whose layer is changed or read
      --json            Print the result as one JSON value
  -h, --help            Show this help

Examples:
  dsh plugin purge --profile headless hello
```

## dsh session

```text
Usage: dsh session [options] <command>...

List, show, export, import and delete the sessions of the home

Commands:
  list    List the sessions stored in the home
  show    Print the summary of one session
  export  Write a session to a portable export file
  import  Store a session from an export file
  delete  Delete a session, its events and its spill files

Options:
  -h, --help  Show this help
```

## dsh session list

```text
Usage: dsh session list [options]

List the sessions stored in the home

Prints one row per session, most recent first: its id, its number of events,
when it was created and the process that last held its lease. Reads the store
without changing it, with or without a host on the home.

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help

Examples:
  dsh session list
  dsh --home ./h session list --json
```

## dsh session show

```text
Usage: dsh session show [options] <id>

Print the summary of one session

Prints the session's header, its number of events and the process that last
held its lease. Reads the store without changing it.

Arguments:
  id  The session's id, as dsh session list prints it

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help

Examples:
  dsh session show 01J9Z3K7Q8
```

## dsh session export

```text
Usage: dsh session export [options] <id>

Write a session to a portable export file

Writes the session's events, from one read snapshot, in the export format that
dsh session import reads; a file name ending in .gz is compressed. The file is
written whole or not at all. Reads the store without changing it, so a session
a host is turning exports up to its last durable event.

Arguments:
  id  The session's id, as dsh session list prints it

Options:
      --out <value>  The file to write, or - for standard output (default -)
      --json         Print the result as one JSON value
  -h, --help         Show this help

Examples:
  dsh session export 01J9Z3K7Q8 --out s.dshx.gz
  dsh session export 01J9Z3K7Q8 > s.dshx
```

## dsh session import

```text
Usage: dsh session import [options] <file>

Store a session from an export file

Reads and validates the whole file first, then stores the session, unheld, in
one transaction: a refused file writes nothing. An id the home already holds is
refused with session/exists unless --id names another.

Arguments:
  file  An export file, or - for standard input

Options:
      --id <value>  Import the session under this id
      --json        Print the result as one JSON value
  -h, --help        Show this help

Examples:
  dsh session import s.dshx.gz
  dsh session import --id copy-1 s.dshx
```

## dsh session delete

```text
Usage: dsh session delete [options] <id>

Delete a session, its events and its spill files

Removes the session and every subagent session it created. A running host on
the home that holds the session idle is asked to let it go first; a session a
host is running a turn in, or another process holds, is refused with
session/owned (status 6) and left as it was.

Arguments:
  id  The session's id, as dsh session list prints it

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help

Examples:
  dsh session delete 01J9Z3K7Q8
```

## dsh store

```text
Usage: dsh store [options] <command>...

Check and rebuild the session store of the home

Commands:
  check    Check the integrity of the session store
  rebuild  Discard and refold the derived data of the store

Options:
  -h, --help  Show this help
```

## dsh store check

```text
Usage: dsh store check [options]

Check the integrity of the session store

Runs SQLite's integrity check and the store's own checks in one snapshot and
writes nothing: a deletion a dead process left half done is reported, not
finished. Damage is printed on standard error and exits 1.

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help

Examples:
  dsh store check
  dsh --home ./h store check --json
```

## dsh store rebuild

```text
Usage: dsh store rebuild [options]

Discard and refold the derived data of the store

Replays each session's events from the start and replaces its derived data (the
core checkpoint and the search documents) with what the replay gives, for the
whole home or one session. Events are never changed. A session a host appended
to during its replay is left as it was and named. With --verify it compares and
changes nothing; a difference is printed on standard error and exits 1.

Options:
      --session <value>  Rebuild only this session
      --verify           Compare with the stored rows and change nothing
      --json             Print the result as one JSON value
  -h, --help             Show this help

Examples:
  dsh store rebuild
  dsh store rebuild --session 01J9Z3K7Q8 --verify
```

## dsh import

```text
Usage: dsh import [options] <command>...

Import sessions written by another program

Commands:
  upstream  Import the format-4 sessions of an upstream directory
  chat      Import the conversations of a chat export of the vendor's website

Options:
  -h, --help  Show this help
```

## dsh import upstream

```text
Usage: dsh import upstream [options] <dir>

Import the format-4 sessions of an upstream directory

Translates every session under <dir> whole: a file of a format other than 4,
or with an event, field or attachment the translation does not map, is refused
whole and writes nothing. Each other session is stored, unheld, with its
attachments first and its events in one transaction. A session an earlier
import of <dir> stored is listed as already imported and left as it is, so the
command can be run again to resume or to add new sessions; a session whose id
the home holds otherwise is refused. A refusal exits non-zero with its reason,
after the other sessions are stored. --dry-run lists the imports and the
refusals the files alone decide, writes nothing to the home, and exits as the
import of them would.

Arguments:
  dir  The upstream sessions directory

Options:
      --dry-run  List what would be imported and refused, writing nothing
      --json     Print the result as one JSON value
  -h, --help     Show this help

Examples:
  dsh import upstream ~/.upstream/sessions --dry-run
  dsh import upstream ~/.upstream/sessions --json
```

## dsh import chat

```text
Usage: dsh import chat [options] <export>

Import the conversations of a chat export of the vendor's website

Stores each conversation of the export, a ZIP or the directory it was extracted
to, as a session of a workspace that can be continued: the branch the website
shows, one turn per question, with its images. The newest 1,000 conversations
are taken. One an earlier import stored is left as it is, unless the website
changed it since. A conversation that cannot be imported is listed with its
reason and the next older one takes its place; an export of another version or
over a limit (512 MiB in all, 256 MiB a file) is refused whole. --dry-run lists
what would be imported and writes nothing; it does not check the workspace.

Arguments:
  export  The export's ZIP file or directory

Options:
      --workspace <id>  The workspace the sessions join; required without --dry-run
      --dry-run         List what would be imported, writing nothing
      --copy            Import conversations the home already holds once more
      --json            Print the result as one JSON value
  -h, --help            Show this help

Examples:
  dsh import chat export.zip --dry-run
  dsh import chat export.zip --workspace ws_0123456789abcdef
```

## dsh config

```text
Usage: dsh config [options] <command>...

Preview and check the composed configuration

Commands:
  show      Print a profile's composed tree and the layer of each value
  validate  Check the configuration of one or every profile

Options:
  -h, --help  Show this help
```

## dsh config show

```text
Usage: dsh config show [options] [profile]

Print a profile's composed tree and the layer of each value

Composes the profile's layers as a launch would and prints every entry and
value with the layer that supplied it, then the issues. Starts no component
and writes nothing to the home.

Arguments:
  profile  The profile, as an argument instead of --profile

Options:
      --profile <name>           The profile whose composition is read
      --defaults                 Leave the profile layer out
      --format <text|yaml|json>  Output form; yaml is one loadable layer document
      --json                     Print the result as one JSON value
  -h, --help                     Show this help

Examples:
  dsh config show --profile headless
  dsh config show headless --format yaml > tree.yml
  dsh --home ./h config show web --defaults --json
```

## dsh config validate

```text
Usage: dsh config validate [options] [file...]

Check the configuration of one or every profile

Checks the composition of the profile, or of every built-in profile, with
each <file> as a layer above the user layer. An issue exits 78 and names its
file, line and field. Starts no component and writes nothing to the home.

Arguments:
  file  A layer file to check above the user layer

Options:
      --profile <name>  The profile whose composition is read
      --json            Print the result as one JSON value
  -h, --help            Show this help

Examples:
  dsh config validate
  dsh config validate --profile web extra.yml
```

## dsh status

```text
Usage: dsh status [options]

Print the hosts running on this home

Reads the runtime records and asks each host for its status. Under each live
host's line, "zone data: <source>" names where it loads time-zone data:
ZONEINFO=<value>, system:<dir>, goroot:<zip> or embedded; --json carries it
as zoneData. A host that does not answer has no zone data line. A host that
exited uncleanly is named on standard error with its crash report and --safe.
No host running exits 4.

Options:
      --json  Print the result as one JSON value; each live host's zoneData is its zone data line
  -h, --help  Show this help

Examples:
  dsh status
  dsh --home ./h status --json
```

## dsh crash

```text
Usage: dsh crash [options]

Print the path of the newest crash report

Writes the report of every host that exited uncleanly, then prints the path
of the newest report under reports/. No report exits 5.

Options:
      --json  Print the result as one JSON value
  -h, --help  Show this help

Examples:
  dsh crash
```

## Profiles

| Profile | Bundles | Summary |
|---|---|---|
| `web` | admin, core, base, web | Start the host and open the web UI |
| `headless` | admin, core, base, headless | Run one task without a UI and print the answer |
| `sdk` | admin, core, base, sdk | Serve the SDK protocol on standard input and output |
| `sdk-minimal` | admin, core, minimal, sdk | Serve the SDK protocol with the minimal agent preset |
| `acp` | admin, core, base, acp | Serve the Agent Client Protocol on standard input and output |

## Exit statuses

| Status | Name | Meaning |
|---|---|---|
| 0 | ok | Success; also help and version |
| 1 | failed | The thing asked for ran and failed |
| 3 | denied | Denied by policy, a guard or a person |
| 4 | unavailable | Unavailable: no host, no endpoint, a capability that is missing |
| 5 | invalid | Invalid input or not found: an unknown session, tool or profile |
| 6 | busy | Busy or conflict |
| 7 | limit | A limit or a timeout ended the work |
| 8 | cancelled | Cancelled, or the outcome is unknown |
| 64 | usage | Usage error: unknown command or flag, a broken rule between flags, a missing argument |
| 70 | fatal | Fatal error with a report written |
| 78 | config | The configuration cannot be composed, or a required entry failed to load |
| 124 | forced | Forced exit: the exit deadline passed during shutdown |
| 125 | stalled | A stdio client stopped reading |
| 130 | interrupted | Interrupted by Ctrl-C |

## Reserved words

No profile may be called: `__complete`, `__completeNoDesc`, `catalog`, `completion`, `config`, `crash`, `help`, `import`, `plugin`, `sandbox`, `sandbox-launch`, `secret`, `session`, `ssh`, `ssh-helper`, `status`, `store`, `tool`, `update`, `version`.

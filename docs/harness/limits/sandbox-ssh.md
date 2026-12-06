# Known limits: Sandbox and SSH

Step 47.7 of [DH-S-47](../impl.md#dh-s-47). Area specification: [areas/sandbox-ssh.md](../areas/sandbox-ssh.md). 14 rows: 9 platform limits and 5 scope boundaries, every unit of the merged [ledger](../trace/ledger.jsonl) with `stage: DH-S-47` for this area, as the [register](../debt/carried-core.md) (sections 6 and 7) words them. A platform limit is a fact of a platform or third party that no design removes; a scope boundary is a line a decision draws on purpose.

**Platform** says where the limit applies: `any` (every platform; Go-runtime limits and every scope boundary), `linux`, `windows`, `macos`, `linux+windows`, or `macos+windows`. A `macos` row is page text only at M4: macOS is not run until its return stage (D-2). **Unit** is the ledger id without its `UP-DEBT-limit.packages.` prefix. **Decision** is the record that states the limit. **The product shows** names the surface that states it where the product has one; the evidence of each row is in the Exit table of [DH-S-47](../../stories/harness-DSH-M4/evidence/DH-S-47.md#exit-table).

| Unit | Class | Platform | The limit | Decision | The product shows |
|---|---|---|---|---|---|
| `UP-DEBT-found.Q3.1` | scope-boundary | `any` | The harness is unaudited, and its sandbox, approvals and permission controls reduce risk but do not guarantee isolation, as upstream says of itself. | [DH-ADR-SANDBOX-11](../areas/sandbox-ssh.md#dh-adr-sandbox-11), [DH-ADR-SECURITY-12](../upstream/security.md#dh-adr-security-12), `DH-T-SANDBOX-17`, `DH-T-SECURITY-1` | `dsh sandbox status`: the DH-ADR-SANDBOX-11 statement, last line |
| `sandbox.sandbox-local.2` | platform-limit | `windows` | On Windows hard-link aliases, unconfined reads and trees stamped by another sandbox are outside what the restricted token can govern. | [DH-ADR-SANDBOX-3](../areas/sandbox-ssh.md#dh-adr-sandbox-3), [DH-ADR-SECURITY-2](../upstream/security.md#dh-adr-security-2) | `dsh sandbox status` on Windows: `Partial`, restricted-token governs fs-write only, one `exposures:` line per other effect |
| `sandbox.sandbox-local.3` | platform-limit | `linux` | An older Linux kernel governs only the Landlock access kinds it knows, so enforcement there is partial. | [DH-ADR-SANDBOX-3](../areas/sandbox-ssh.md#dh-adr-sandbox-3), [DH-ADR-NATIVESYSTEM-2](../libs/node-addon-system.md#dh-adr-nativesystem-2) | page text only |
| `sandbox.sandbox-local.4` | platform-limit | `macos` | The macOS backend depends on the deprecated sandbox-exec program. | [DH-D-SANDBOX-5](../areas/sandbox-ssh.md#dh-d-sandbox-5), [DH-ADR-SECURITY-2](../upstream/security.md#dh-adr-security-2) | page text only |
| `sandbox.sandbox-policy.2` | scope-boundary | `any` | The sandbox policy has a file mode and a network setting but no knob for process policy. | [DH-ADR-SANDBOX-3](../areas/sandbox-ssh.md#dh-adr-sandbox-3), [DH-ADR-SECURITY-10](../upstream/security.md#dh-adr-security-10), [DH-D-SANDBOX-7](../areas/sandbox-ssh.md#dh-d-sandbox-7) | `dsh sandbox status`: each backend governs only fs-write, network, harness-home and delegated-execution |
| `sandbox.sandbox-windows-acl.6` | platform-limit | `windows` | A program confined by the Windows token cannot give its own children named-pipe standard streams. | [DH-D-SANDBOX-6](../areas/sandbox-ssh.md#dh-d-sandbox-6) | page text only |
| `sandbox.sandbox-windows-acl.7` | platform-limit | `windows` | The first access grant on a directory walks every descendant, which can take tens of seconds on a large tree. | [DH-ADR-SANDBOX-6](../areas/sandbox-ssh.md#dh-adr-sandbox-6) | page text only |
| `sandbox.sandbox-windows-acl.8` | platform-limit | `windows` | The Windows token restricts writes only; reads are unconfined and sockets cannot be restricted. | [DH-ADR-SECURITY-10](../upstream/security.md#dh-adr-security-10), [DH-D-SANDBOX-7](../areas/sandbox-ssh.md#dh-d-sandbox-7) | `dsh sandbox status` on Windows: `Partial`, restricted-token governs fs-write only, one `exposures:` line per other effect |
| `sandbox.sandbox-windows-acl.9` | platform-limit | `windows` | A Low-integrity child cannot read objects that another AppContainer-based tool stamped with a package identifier. | [DH-ADR-SANDBOX-6](../areas/sandbox-ssh.md#dh-adr-sandbox-6) | page text only |
| `sandbox.sandbox.1` | scope-boundary | `any` | The sandbox policy expresses file effects and a network setting; it expresses no process, system-call or device restriction. | [DH-ADR-SANDBOX-3](../areas/sandbox-ssh.md#dh-adr-sandbox-3), [DH-ADR-SECURITY-10](../upstream/security.md#dh-adr-security-10), [DH-D-SANDBOX-7](../areas/sandbox-ssh.md#dh-d-sandbox-7) | `dsh sandbox status`: each backend governs only fs-write, network, harness-home and delegated-execution |
| `ssh.sandbox-ssh.1` | platform-limit | `linux+windows` | Remote confinement does not restrict process visibility, and a remote backend that is partial stays partial. | [DH-D-SANDBOX-9](../areas/sandbox-ssh.md#dh-d-sandbox-9), [DH-ADR-SANDBOX-3](../areas/sandbox-ssh.md#dh-adr-sandbox-3) | page text only |
| `ssh.sandbox-ssh.2` | platform-limit | `any` | The SSH host and the helper installed on it are trusted infrastructure. | [DH-ADR-SANDBOX-8](../areas/sandbox-ssh.md#dh-adr-sandbox-8) | page text only |
| `ssh.ssh-helper-runtime.1` | scope-boundary | `any` | The remote helper does not run on a Windows remote host; the musl half of the upstream limit is gone. | [DH-ADR-SANDBOX-8](../areas/sandbox-ssh.md#dh-adr-sandbox-8), [DH-ADR-NATIVESYSTEM-3](../libs/node-addon-system.md#dh-adr-nativesystem-3), [DH-D-SANDBOX-9](../areas/sandbox-ssh.md#dh-d-sandbox-9) | page text only |
| `ssh.ssh.1` | scope-boundary | `any` | A Windows machine cannot be the remote host, and a lost operation is never replayed; provisioning and reconnect, the other two missing pieces, now exist. | [DH-ADR-SANDBOX-8](../areas/sandbox-ssh.md#dh-adr-sandbox-8), [DH-ADR-SANDBOX-10](../areas/sandbox-ssh.md#dh-adr-sandbox-10), [DH-ADR-SANDBOX-7](../areas/sandbox-ssh.md#dh-adr-sandbox-7), [DH-D-SANDBOX-9](../areas/sandbox-ssh.md#dh-d-sandbox-9) | page text only |

## What `dsh sandbox status` reports

`dsh sandbox status` prints the state (`Full`, `Partial` or `Unconfined`), the backend chain, then an `exposures:` block with one line per effect no backend governs on this machine, and ends with this statement ([DH-ADR-SANDBOX-11](../areas/sandbox-ssh.md#dh-adr-sandbox-11)):

> The sandbox, approvals and permission controls reduce risk and are not a guarantee of isolation; this design has had no security review, as upstream had none.

The exposures it can list:

| Effect | Line in the report | Where |
|---|---|---|
| `fs-write` | a command can write, delete or rename files outside the write roots | any machine with no available backend (`Unconfined`) |
| `network` | a command can reach the network | Windows (restricted token); Linux where only Landlock is available |
| `harness-home` | a command can write the harness home | Windows; Linux before the home exists |
| `delegated-execution` | a command can ask a same-user service (a session bus, a task scheduler) to run a program outside the sandbox | Windows; Linux where only Landlock is available |

A backend can report another reachable effect that the policy does not promise; it is listed too, as "a command can reach this effect, which no backend in the chain governs".

On Windows the restricted token governs file writes only, so the state is `Partial` with `network`, `harness-home` and `delegated-execution` listed. On Linux with bubblewrap installed and an existing home the state is `Full` and the block reads `exposures: none`; the statement is printed either way.

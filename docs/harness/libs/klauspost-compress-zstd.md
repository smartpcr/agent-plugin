# klauspost/compress zstd: Go specification

> **Status: design, built with the upstream importer (DH-D-STORE-10, C178).** Written
> before `internal/session/upstreamimport` imports the package (M5-C-3). Statements that
> are reasoning and not read from source open with "Inference".

| | |
|---|---|
| **Library ID** | `DH-LIB-NODEZLIBZSTD` (declared in [node-fs-path-os-zlib.md](node-fs-path-os-zlib.md); this document justifies its one use) |
| **Upstream unit** | `UP-DEP-node:zlib` (Zstandard half) |
| **Upstream version** | the Node.js built-in of the pinned upstream toolchain |
| **Kind** | Node built-in, used by upstream's JSONL session backend |
| **Used by** | `packages/session/session-persistence-jsonl` (writes and reads `session.vN.jsonl.zstd`) |
| **Go choice** | named Go module: `github.com/klauspost/compress/zstd`, decoder only |
| **Related areas** | [../areas/session-store.md](../areas/session-store.md) (DH-ADR-STORE-11, DH-D-STORE-10), [../upstream/session-and-persistence.md](../upstream/session-and-persistence.md) §5.2 |

## 1. What it is and why the harness needs it

Zstandard is a compression format. Upstream's shipped session backend stores each session
as a concatenation of independent, checksummed Zstandard frames: one frame for the header
line, then one per appended batch (upstream/session-and-persistence.md §5.2). People who
used upstream keep their history in those files.

The Go store never writes Zstandard: its database is stock SQLite and its export is plain
lines, optionally gzip (DH-D-STORE-7). The only reader of Zstandard is the deferred,
one-way importer of upstream format 4 (DH-ADR-11, DH-ADR-STORE-11), which must decompress
those files to translate them. The standard library has no public Zstandard package
(`internal/zstd` is not importable), so a module is needed.

## 2. How the harness uses it

| Use site | What it is used for | API used |
|---|---|---|
| `internal/session/upstreamimport` | Decompress an upstream `session.vN.jsonl.zstd` file, every concatenated frame, as one stream of lines | `zstd.NewReader`, `WithDecoderConcurrency(1)`, `WithDecoderMaxMemory`, `WithDecoderMaxWindow`, `Decoder.Close` |

No encoder is linked into `dsh`: the importer's tests build compressed fixtures with
`zstd.NewWriter`, which is test-only. `internal/host/listen` keeps its own use of the module
(`gzhttp`, with zstd negotiation disabled, [compression.md](compression.md)).

## 3. Tech debt upstream carries

| Debt ID | What it is | Evidence | Resolution in Go |
|---|---|---|---|
| `limit.session-persistence-jsonl.3` | Compressed logs cannot be read line by line | upstream/session-and-persistence.md §5.2 | The Go store keeps no compressed log; the importer decompresses once, streaming, and never writes Zstandard |

## 4. Requirements for the Go implementation

| Req ID | Requirement | Comes from |
|---|---|---|
| `DH-LIB-NODEZLIBZSTD-R4` | Read every frame of a concatenation of independent frames as one byte stream | upstream §5.2, one frame per batch |
| `DH-LIB-NODEZLIBZSTD-R5` | Verify each frame's checksum and refuse a damaged or torn frame instead of returning its bytes | upstream §5.4, "damage is reported, nothing is repaired" |
| `DH-LIB-NODEZLIBZSTD-R6` | Bound the decoder's memory and window, so a hostile file cannot exhaust the machine | the importer reads files from outside the home |
| `DH-LIB-NODEZLIBZSTD-R7` | Pure Go, no cgo, on Linux, Windows and macOS | the build is cgo-free (`CGO_ENABLED=0`) |

## 5. Go choice

**Decision.** `github.com/klauspost/compress/zstd` at the module version already in
`src/harness/go.mod` (v1.20.4), decoder only.

**Why.** The module is already linked and licence-reviewed for `host/listen`
([compression.md](compression.md)), so the importer adds a package, not a module (M5
architecture, "already linked; no new module"). Its decoder reads concatenated frames by
default (R4), checks the content checksum of every frame that carries one (R5), takes a
memory and window limit (R6), and is pure Go (R7).

| Option | Pros | Cons | Verified facts |
|---|---|---|---|
| `github.com/klauspost/compress/zstd` (chosen) | Already in the module graph; streaming; limits; pure Go | A second package of the module in the binary (decoder tables) | v1.20.4 in go.mod and go.sum; BSD-3-Clause (zstd) with an MIT xxhash copy; pkg.go.dev checked when compression.md chose the module |
| `github.com/DataDog/zstd` | Reference C implementation | cgo; a new module | Refused: the build is cgo-free |
| Standard library `internal/zstd` | No dependency | Not importable outside the standard library | Go 1.2x source tree |

**Tradeoff.** The binary grows by the decoder; no other package may use it.

## 6. Design notes

`upstreamimport` opens one decoder per file with concurrency 1, a 256 MiB memory limit and
a 128 MiB window limit, reads lines through a bounded line reader, and closes the decoder
when the file is done, so no goroutine outlives the import. A decode error refuses the whole
file with `upstream/malformed`; nothing of it is written. The archtest entry `M5 rule 4:
single importer`, added by Stage 1.3 of the M5 plan (P-13), limits importers of the package
to `internal/session/upstreamimport` and `internal/host/listen`; the importer's stage adds no
rule of its own and merges after it.

## 7. Risks and open questions

- Inference: a real upstream file may use a dictionary; the decoder then refuses it, and the
  file is refused whole. R-8 regenerates the fixture from the first real file the counted
  50.9 run accepts.

## 8. Verification

| Test ID | Kind | Proves | How |
|---|---|---|---|
| `DH-T-STORE-16` | local | R4, R5 | `upstreamimport` tests import the format-4 fixture compressed as several frames to the same dump as the plain file, and refuse a truncated frame whole |

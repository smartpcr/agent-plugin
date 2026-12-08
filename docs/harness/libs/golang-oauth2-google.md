# Google application-default credentials (golang.org/x/oauth2/google) for Vertex: Go specification

> **Status: chosen, not imported.** Recorded by M5 Stage 4.1 before any import (M5-C-3):
> no `go.mod` in the repository requires these modules for Vertex yet. The Vertex provider
> ([DH-D-LLM-8](../areas/llm.md#dh-d-llm-8)) adds them, behind the build tag `dsh_vertex`
> only. Statements that are reasoning and not read from source open with "Inference".
>
> **How each fact was checked, on 2026-12-08.** `go list -m -json <module>@latest`, then a
> throwaway module importing only `golang.org/x/oauth2/google`, `go mod tidy`, `go list -deps`
> for linux, windows and darwin with `CGO_ENABLED=0`, and reading each licence and the
> source in the module cache (Go 1.27.4).

| | |
|---|---|
| **Library ID** | `DH-LIB-GOOGLEADC` |
| **Upstream unit** | None of its own. Upstream reaches Vertex through its provider library; [DH-ADR-PIAI-3](earendil-works-pi.md#dh-adr-piai-3) allows a vendor module for authentication only |
| **Upstream version** | n/a |
| **Kind** | runtime, build-tagged (`dsh_vertex`), not in the default binary |
| **Used by** | `internal/llm/provider/vertex` (component `llm.vertex`) |
| **Go choice** | `golang.org/x/oauth2/google` (application-default credentials and token refresh) |
| **Related areas** | [../areas/llm.md](../areas/llm.md) ([DH-D-LLM-8](../areas/llm.md#dh-d-llm-8)) |

## 1. What it is and why the harness needs it

Vertex accepts a bearer token minted from Google application-default credentials (ADC):
the file named by `GOOGLE_APPLICATION_CREDENTIALS`, the user's `gcloud` credentials file,
or the metadata server of a Google Cloud machine. Finding those credentials and
refreshing the token is vendor security code ([DH-ADR-PIAI-3](earendil-works-pi.md#dh-adr-piai-3)).
The request body and the stream are Vertex's form of the Messages or Gemini protocol and
are handled by harness drivers.

## 2. How the harness uses it

| Package | What it is used for | API used |
|---|---|---|
| `golang.org/x/oauth2/google` | Find ADC and get a refreshing token source | `google.FindDefaultCredentialsWithParams` (`google/default.go:231`), `Credentials.TokenSource` |
| `golang.org/x/oauth2` | Token type and refresh | `oauth2.TokenSource.Token` |
| `cloud.google.com/go/compute/metadata` | Linked by `google`; the metadata server source | none directly; its host is set by `GCE_METADATA_HOST` (`metadata.go:46`) |

## 3. Tech debt

None found. The search covered both modules' `go.mod` files and the packages above; no
`replace`, no retracted version and no `import "C"`.

## 4. Requirements for the Go implementation

| Req ID | Requirement | Comes from |
|---|---|---|
| `DH-LIB-GOOGLEADC-R1` | Credentials come only from ADC already on the machine; missing ADC fails with `llm/missing-credential` before any I/O | [DH-D-LLM-8](../areas/llm.md#dh-d-llm-8), DH-ADR-41 |
| `DH-LIB-GOOGLEADC-R2` | Every Vertex request carries a current bearer token, refreshed before expiry | Vertex API |
| `DH-LIB-GOOGLEADC-R3` | The modules are linked only into a build with the tag `dsh_vertex` | D-M5-3, INV-M5-6 |
| `DH-LIB-GOOGLEADC-R4` | The metadata endpoint can be pointed at a loopback fake by `GCE_METADATA_HOST` | M5 Phase 5 scenarios |

## 5. Go choice

**Decision.** `golang.org/x/oauth2/google`, behind `dsh_vertex`.

| Module | Version | Licence | Why linked |
|---|---|---|---|
| `golang.org/x/oauth2` | v0.38.0 | BSD-3-Clause | `oauth2`, `oauth2/google` |
| `cloud.google.com/go/compute/metadata` | v0.3.0 | Apache-2.0 | by `oauth2/google` |

| Option | Pros | Cons |
|---|---|---|
| chosen: `golang.org/x/oauth2/google` | Two modules; the Go project's own OAuth module | Older ADC code path than `cloud.google.com/go/auth` |
| `cloud.google.com/go/auth` v0.24.5 | Newer ADC library | More modules in the tagged build |
| own ADC reader | No vendor module | Re-implements every credential file kind |

**Tradeoff.** The newer `cloud.google.com/go/auth` is not used; switching is a library
change recorded here first.

## 6. Design notes

The provider calls `FindDefaultCredentialsWithParams` once per route with the
`cloud-platform` scope and keeps the returned token source; it never starts the
`gcloud` sign-in. Inference: `oauth2.ReuseTokenSource` serialises refresh inside one
process; the cross-process lock of [DH-D-LLM-4](../areas/llm.md#dh-d-llm-4) is the
provider's own.

## 7. Risks and open questions

- `golang.org/x/oauth2` is also a candidate for other uses (named in
  [DH-ADR-PIAI-3](earendil-works-pi.md#dh-adr-piai-3)); `modcheck` treats it as a cloud
  module, so a later non-cloud use must update this record and the registry together.

## 8. Verification

| Test ID | Kind | Proves | How |
|---|---|---|---|
| `DH-T-GOOGLEADC-1` | local | `DH-LIB-GOOGLEADC-R3` | `harness-gate` cross-compile gate: the `dsh_vertex` build compiles and the untagged `go list -deps ./cmd/dsh` names no Google cloud package |
| `DH-T-GOOGLEADC-2` | local | `DH-LIB-GOOGLEADC-R2`, `-R4` | `internal/testkit/cloudcred`: the fake metadata token endpoint requires `Metadata-Flavor: Google` and issues an expiring token |
| `DH-T-GOOGLEADC-3` | local | this record | `modcheck`: every Google cloud module in a `go.mod` is a row of the module table of section 5 |

## 9. Units dispositioned by this spec

None; this item is new in M5.

# AWS SDK for Go v2 (credential chain and SigV4 signing for Bedrock): Go specification

> **Status: chosen, not imported.** Recorded by M5 Stage 4.1 before any import (M5-C-3):
> no `go.mod` in the repository requires these modules yet. The Bedrock provider
> ([DH-D-LLM-7](../areas/llm.md#dh-d-llm-7)) adds them, behind the build tag `dsh_bedrock`
> only. Statements that are reasoning and not read from source open with "Inference".
>
> **How each fact was checked, on 2026-12-08.** `go list -m -json <module>@latest`, then a
> throwaway module importing only the chosen packages, `go mod tidy`, `go list -deps` for
> linux, windows and darwin with `CGO_ENABLED=0`, and reading each licence and the source
> in the module cache (Go 1.27.4).

| | |
|---|---|
| **Library ID** | `DH-LIB-AWSSDK` |
| **Upstream unit** | None of its own. Upstream reaches Bedrock through its provider library; [DH-ADR-PIAI-3](earendil-works-pi.md#dh-adr-piai-3) allows a vendor module for authentication only |
| **Upstream version** | n/a |
| **Kind** | runtime, build-tagged (`dsh_bedrock`), not in the default binary |
| **Used by** | `internal/llm/provider/bedrock` (component `llm.bedrock`) |
| **Go choice** | `github.com/aws/aws-sdk-go-v2/config` (credential chain), `github.com/aws/aws-sdk-go-v2/aws/signer/v4` (request signing), `github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream` (response framing) |
| **Related areas** | [../areas/llm.md](../areas/llm.md) ([DH-D-LLM-7](../areas/llm.md#dh-d-llm-7)) |

## 1. What it is and why the harness needs it

Bedrock accepts only requests signed with AWS Signature Version 4 (SigV4) over credentials
that the user already holds: environment keys, the shared profile, single sign-on, a web
identity token, a container credentials endpoint or the instance metadata service. The
credential chain that finds and refreshes them, and the signature itself, are security
code that should come from the vendor ([DH-ADR-PIAI-3](earendil-works-pi.md#dh-adr-piai-3)).
Bedrock streams its response in the `application/vnd.amazon.eventstream` binary framing;
the vendor's decoder reads it and the harness driver maps each decoded Messages event.

## 2. How the harness uses it

| Package | What it is used for | API used |
|---|---|---|
| `github.com/aws/aws-sdk-go-v2/config` | Load the default credential chain and region without starting a sign-in | `config.LoadDefaultConfig`, `aws.Config.Credentials.Retrieve` |
| `github.com/aws/aws-sdk-go-v2/aws/signer/v4` | Sign each Bedrock request | `v4.NewSigner`, `Signer.SignHTTP` (`aws/signer/v4/v4.go:268`) |
| `github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream` | Decode the streamed response frames | `eventstream.NewDecoder`, `Decoder.Decode` |

`service/bedrockruntime` is not used: the harness owns the wire and the driver
([DH-ADR-PIAI-3](earendil-works-pi.md#dh-adr-piai-3)).

## 3. Tech debt

None found for the chosen packages. The search covered the module's `go.mod` files and
the packages above; no `replace`, no retracted version and no `import "C"`.

## 4. Requirements for the Go implementation

| Req ID | Requirement | Comes from |
|---|---|---|
| `DH-LIB-AWSSDK-R1` | Credentials come only from the chain already configured on the machine; a missing credential fails with `llm/missing-credential` before any I/O | [DH-D-LLM-7](../areas/llm.md#dh-d-llm-7), DH-ADR-41 |
| `DH-LIB-AWSSDK-R2` | Every Bedrock request carries a valid SigV4 signature for service `bedrock` and the configured region | Bedrock API |
| `DH-LIB-AWSSDK-R3` | The modules are linked only into a build with the tag `dsh_bedrock` | D-M5-3, INV-M5-6 |
| `DH-LIB-AWSSDK-R4` | The credential endpoints can be pointed at loopback fakes by the vendor's own variables (`AWS_CONTAINER_CREDENTIALS_FULL_URI`, `AWS_EC2_METADATA_SERVICE_ENDPOINT`) | M5 Phase 5 scenarios |

## 5. Go choice

**Decision.** The three packages above, behind `dsh_bedrock`.

**Why.** They are the vendor's own chain and signer; no package of the service client
is linked. The container endpoint accepts plain HTTP only on a loopback host
(`config/local.go`, `isLoopbackHost`), which is what the fakes use.

| Module | Version | Licence | Why linked |
|---|---|---|---|
| `github.com/aws/aws-sdk-go-v2` | v1.49.0 | Apache-2.0 | `aws`, `aws/signer/v4` |
| `github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream` | v1.7.29 | Apache-2.0 | response framing |
| `github.com/aws/aws-sdk-go-v2/config` | v1.33.27 | Apache-2.0 | credential chain |
| `github.com/aws/aws-sdk-go-v2/credentials` | v1.21.8 | Apache-2.0 | by `config` |
| `github.com/aws/aws-sdk-go-v2/feature/ec2/imds` | v1.20.12 | Apache-2.0 | by `config` |
| `github.com/aws/aws-sdk-go-v2/internal/configsources` | v1.5.15 | Apache-2.0 | by `config` |
| `github.com/aws/aws-sdk-go-v2/internal/endpoints/v2` | v2.8.15 | Apache-2.0 | by `config` |
| `github.com/aws/aws-sdk-go-v2/internal/v4a` | v1.5.15 | Apache-2.0 | by `config` |
| `github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding` | v1.13.27 | Apache-2.0 | by `config` |
| `github.com/aws/aws-sdk-go-v2/service/internal/presigned-url` | v1.14.15 | Apache-2.0 | by `config` |
| `github.com/aws/aws-sdk-go-v2/service/signin` | v1.14.3 | Apache-2.0 | by `config` |
| `github.com/aws/aws-sdk-go-v2/service/sso` | v1.39.8 | Apache-2.0 | single sign-on profile (cached token only) |
| `github.com/aws/aws-sdk-go-v2/service/ssooidc` | v1.44.8 | Apache-2.0 | refresh of a cached single sign-on token |
| `github.com/aws/aws-sdk-go-v2/service/sts` | v1.55.0 | Apache-2.0 | web identity and assumed roles |
| `github.com/aws/smithy-go` | v1.28.11 | Apache-2.0 | by all of the above |

| Option | Pros | Cons |
|---|---|---|
| chosen: `config` + `aws/signer/v4` + `aws/protocol/eventstream` | Vendor chain and signer; no service client | Fifteen modules in the tagged build |
| `service/bedrockruntime` | Typed client | Owns the wire the harness driver must own; larger graph |
| own SigV4 and own chain | No vendor module | Security code written twice; the chain has many sources |

**Tradeoff.** The tagged binary carries fifteen modules; the default binary carries none.

## 6. Design notes

The provider builds one `aws.Config` per route with `config.LoadDefaultConfig` and never
passes an option that starts a sign-in. It retrieves credentials before the first byte is
sent, so a missing chain fails as `llm/missing-credential` without I/O. Inference: the
SDK's own retryer is not used, because the shared transport owns retries.

## 7. Risks and open questions

- `config` links `service/sso` and `service/ssooidc`; they refresh a cached token and do
  not open a browser. The provider still must not call any device-authorization API
  (INV-M5-11).
- `smithy-go` resolves to v1.28.11 by minimum version selection although v1.28.14 exists.

## 8. Verification

| Test ID | Kind | Proves | How |
|---|---|---|---|
| `DH-T-AWSSDK-1` | local | `DH-LIB-AWSSDK-R3` | `harness-gate` cross-compile gate: the `dsh_bedrock` build compiles and the untagged `go list -deps ./cmd/dsh` names no `github.com/aws` package |
| `DH-T-AWSSDK-2` | local | `DH-LIB-AWSSDK-R2`, `-R4` | `internal/testkit/cloudcred`: the fake Bedrock endpoint rejects a request whose SigV4 signature does not verify |
| `DH-T-AWSSDK-3` | local | this record | `modcheck`: every `github.com/aws` module in a `go.mod` is a row of the module table of section 5 |

## 9. Units dispositioned by this spec

None; this item is new in M5.

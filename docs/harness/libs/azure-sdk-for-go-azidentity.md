# Azure Identity for Go (azidentity) for Azure OpenAI with Microsoft Entra ID: Go specification

> **Status: chosen, not imported.** Recorded by M5 Stage 4.1 before any import (M5-C-3):
> no `go.mod` in the repository requires these modules yet. The Azure Entra provider
> ([DH-D-LLM-9](../areas/llm.md#dh-d-llm-9)) adds them, behind the build tag `dsh_azure`
> only. Statements that are reasoning and not read from source open with "Inference".
>
> **How each fact was checked, on 2026-12-08.** `go list -m -json <module>@latest`, then a
> throwaway module importing only `azidentity`, `go mod tidy`, `go list -deps` for linux,
> windows and darwin with `CGO_ENABLED=0`, and reading each licence and the source in the
> module cache (Go 1.27.4).

| | |
|---|---|
| **Library ID** | `DH-LIB-AZIDENTITY` |
| **Upstream unit** | None of its own. Upstream reaches Azure OpenAI with a key; [DH-ADR-PIAI-3](earendil-works-pi.md#dh-adr-piai-3) allows a vendor module for authentication only |
| **Upstream version** | n/a |
| **Kind** | runtime, build-tagged (`dsh_azure`), not in the default binary |
| **Used by** | `internal/llm/provider/azureentra` (component `llm.azure-entra`) |
| **Go choice** | `github.com/Azure/azure-sdk-for-go/sdk/azidentity` (Entra token credentials) |
| **Related areas** | [../areas/llm.md](../areas/llm.md) ([DH-D-LLM-9](../areas/llm.md#dh-d-llm-9)) |

## 1. What it is and why the harness needs it

Azure OpenAI deployments that refuse keys accept a Microsoft Entra ID bearer token for
the scope `https://cognitiveservices.azure.com/.default`. The token comes from an
identity already present on the machine: a service principal in the environment, a
workload identity file, a managed identity, or the Azure CLI's signed-in account.
Obtaining and caching that token is vendor security code
([DH-ADR-PIAI-3](earendil-works-pi.md#dh-adr-piai-3)). The wire is Chat Completions or
Responses and is handled by the harness drivers.

## 2. How the harness uses it

| Package | What it is used for | API used |
|---|---|---|
| `github.com/Azure/azure-sdk-for-go/sdk/azidentity` | Non-interactive token credentials | `NewClientSecretCredential`, `NewClientCertificateCredential`, `NewWorkloadIdentityCredential`, `NewManagedIdentityCredential`, `NewAzureCLICredential`, `GetToken` |
| `github.com/Azure/azure-sdk-for-go/sdk/azcore` | Linked by `azidentity`; token and option types | `policy.TokenRequestOptions`, `azcore.AccessToken` |

The authority host is taken from `AZURE_AUTHORITY_HOST` (`azidentity.go:28`), which is
how the fake Entra endpoint is reached in tests. That variable alone is not enough: the
authentication library sends instance discovery for any host outside its trusted list
to `https://login.microsoftonline.com/common/discovery/instance`
(`apps/internal/oauth/resolvers.go:163`, `ops/authority/authority.go:714-719`), so the
provider sets `DisableInstanceDiscovery: true` in the options of every credential that
talks to the authority (requirement R4). `NewDefaultAzureCredential` and
`NewInteractiveBrowserCredential` are not called (requirement R1).

## 3. Tech debt

None found. The search covered the `go.mod` files of the linked modules; no `replace`,
no retracted version and no `import "C"`.

## 4. Requirements for the Go implementation

| Req ID | Requirement | Comes from |
|---|---|---|
| `DH-LIB-AZIDENTITY-R1` | Only non-interactive credentials are constructed; no sign-in, browser or device code flow is started; a missing identity fails with `llm/missing-credential` before any I/O | [DH-D-LLM-9](../areas/llm.md#dh-d-llm-9), DH-ADR-41, INV-M5-11 |
| `DH-LIB-AZIDENTITY-R2` | An expired token is refreshed once, under the cross-process lock of [DH-D-LLM-4](../areas/llm.md#dh-d-llm-4) | [DH-D-LLM-9](../areas/llm.md#dh-d-llm-9) |
| `DH-LIB-AZIDENTITY-R3` | The modules are linked only into a build with the tag `dsh_azure` | D-M5-3, INV-M5-6 |
| `DH-LIB-AZIDENTITY-R4` | The token endpoint can be pointed at a loopback fake by `AZURE_AUTHORITY_HOST`; every credential that talks to the authority (client secret, certificate, assertion, workload identity) is built with `DisableInstanceDiscovery: true`, so no instance discovery request leaves loopback | M5 Phase 5 scenarios, loopback-only egress |

## 5. Go choice

**Decision.** `azidentity`, behind `dsh_azure`.

| Module | Version | Licence | Why linked |
|---|---|---|---|
| `github.com/Azure/azure-sdk-for-go/sdk/azidentity` | v1.15.0 | MIT | token credentials |
| `github.com/Azure/azure-sdk-for-go/sdk/azcore` | v1.24.1 | MIT | by `azidentity` |
| `github.com/Azure/azure-sdk-for-go/sdk/internal` | v1.13.1 | MIT | by `azcore` |
| `github.com/AzureAD/microsoft-authentication-library-for-go` | v1.10.1 | MIT | token acquisition and cache |
| `github.com/golang-jwt/jwt/v5` | v5.4.0 | MIT | client assertions |
| `github.com/google/uuid` | v1.6.0 | BSD-3-Clause | correlation IDs |
| `github.com/kylelemons/godebug` | v1.1.0 | Apache-2.0 | by the authentication library |
| `github.com/pkg/browser` | v0.0.0-20240102092130-5ac0b6a4141c | BSD-2-Clause | linked by the authentication library's public client (`apps/public/public.go:43`); never reached (R1) |
| `golang.org/x/crypto` | v0.60.0 | BSD-3-Clause | certificates (raises the current pin v0.59.0) |
| `golang.org/x/sync` | v0.25.0 | BSD-3-Clause | by `azcore` |
| `golang.org/x/sys` | v0.50.0 | BSD-3-Clause | by `azidentity` |

| Option | Pros | Cons |
|---|---|---|
| chosen: `azidentity` with non-interactive credentials only | Vendor token cache and every Entra source | Links `pkg/browser` through the public client |
| `azidentity` `DefaultAzureCredential` | One call | Its chain order is the SDK's, and it can reach developer tools the user did not choose |
| own client-credentials request with `golang.org/x/oauth2` | Fewer modules | Re-implements managed identity, workload identity and CLI token sources |

**Tradeoff.** The tagged binary links the browser opener even though it is never called.

## 6. Design notes

The provider picks one credential kind from the route's configuration and constructs only
that credential. It calls `GetToken` before the first byte of the model request is sent,
so a missing identity fails without model I/O. The Azure CLI credential runs `az` as a
subprocess (`developer_credential_util.go` imports `os/exec`); Inference: that process
is owned by the provider call and ended with its context.

The provider sets `DisableInstanceDiscovery: true` on the client secret, certificate,
client assertion and workload identity credential options (R4). Why: the authentication
library validates any authority host outside its trusted list by asking the public
`login.microsoftonline.com` instance discovery endpoint, never the configured host, so
a loopback or sovereign authority would otherwise trigger a request to the real Entra
service, or fail offline before reaching the authority. With it set, the library goes
straight to `{authority}/{tenant}/v2.0/.well-known/openid-configuration`. Tradeoff: the
library no longer checks that the host is a known Entra instance; the host comes only
from the operator's configuration or `AZURE_AUTHORITY_HOST`, which the operator already
trusts. Managed identity and Azure CLI credentials do not call the authority and have no
such option. The fake in `internal/testkit/cloudcred` serves no instance discovery, so a
client that omits the option fails rather than silently passing.

## 7. Risks and open questions

- `github.com/pkg/browser` is linked; a later review must confirm that no code path of the
  provider reaches `InteractiveBrowserCredential` (INV-M5-11).
- Adding the module raises `golang.org/x/crypto` from v0.59.0 to v0.60.0 for the whole
  `src/harness` module; the pin change is reviewed with the import.

## 8. Verification

| Test ID | Kind | Proves | How |
|---|---|---|---|
| `DH-T-AZIDENTITY-1` | local | `DH-LIB-AZIDENTITY-R3` | `harness-gate` cross-compile gate: the `dsh_azure` build compiles and the untagged `go list -deps ./cmd/dsh` names no `github.com/Azure` package |
| `DH-T-AZIDENTITY-2` | local | `DH-LIB-AZIDENTITY-R2`, `-R4` | `internal/testkit/cloudcred`: the fake Entra authority serves tenant discovery and no instance discovery; its token endpoint issues expiring tokens and counts requests |
| `DH-T-AZIDENTITY-3` | local | this record | `modcheck`: every Azure module in a `go.mod` is a row of the module table of section 5 |

## 9. Units dispositioned by this spec

None; this item is new in M5.

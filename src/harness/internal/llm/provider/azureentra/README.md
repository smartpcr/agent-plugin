# azureentra

Azure OpenAI route with an Entra bearer token (DH-D-LLM-9), built only under the `dsh_azure` tag as the `llm.azure-entra` component. It serves the Chat Completions and Responses drivers.

Supported identities are non-interactive only: `client-secret`, `client-certificate`, `workload-identity` and `managed-identity`. `azure-cli` is refused with `llm/missing-credential` before `az` runs, because `az`'s own requests would not go through egress. The token is shared through the home's secrets directory and refreshed under the secret store's lock.

## Credential origins (P-60)

azidentity sends every request through an egress client, set as `ClientOptions.Transport`. Each client holds a `model-request` permit that the sharing gate gave for one origin. List each origin in two places:

- the route's `credentialOrigins`;
- the gate's `sharing.kinds.model-request.origins`.

| Identity | Origin to list |
| --- | --- |
| Secret, certificate or workload identity | the Entra authority, `https://login.microsoftonline.com`, or the `AZURE_AUTHORITY_HOST` origin |
| Managed identity | the identity endpoint, `http://169.254.169.254`, or the `IDENTITY_ENDPOINT` / `MSI_ENDPOINT` origin |

The gate's setting, `sharing.kinds.model-request`:

```json
{ "enabled": true, "endpoint": "https://my-resource.openai.azure.com", "origins": ["https://login.microsoftonline.com"] }
```

The `llm.azure-entra` component's configuration:

```json
{ "endpoint": "https://my-resource.openai.azure.com", "identity": "client-secret", "models": ["gpt-4o"], "credentialOrigins": ["https://login.microsoftonline.com"] }
```

None is listed by default. Each of the following fails before any request:

- a route that names no origin: `llm/missing-credential`;
- an origin the gate does not list: `sharing/origin-not-allowed`;
- an origin the route does not name: `egress/not-permitted`.

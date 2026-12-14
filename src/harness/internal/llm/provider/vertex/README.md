# vertex

Google Vertex AI route (DH-D-LLM-8), built only under the `dsh_vertex` tag as the `llm.vertex` component. It serves the Gemini and Messages drivers, and project and location are inputs. Requests carry a bearer token from the application-default credentials file:

- `GOOGLE_APPLICATION_CREDENTIALS`;
- otherwise gcloud's `application_default_credentials.json` under `CLOUDSDK_CONFIG`, `%APPDATA%\gcloud` or `~/.config/gcloud`.

Only the `service_account` and `authorized_user` types are read. The GCE metadata server is not supported: with no file the attempt fails `llm/missing-credential` before any I/O, and `GCE_METADATA_HOST` is never contacted.

## Credential origins (P-60)

The file's token requests go through an egress client. That client holds a `model-request` permit that the sharing gate gave for the origin of the file's `token_uri`. When the file names none, the origin is `https://oauth2.googleapis.com`. List that origin in two places:

- the route's `credentialOrigins`;
- the gate's `sharing.kinds.model-request.origins`.

The gate's setting, `sharing.kinds.model-request`:

```json
{ "enabled": true, "endpoint": "https://us-central1-aiplatform.googleapis.com", "origins": ["https://oauth2.googleapis.com"] }
```

The `llm.vertex` component's configuration:

```json
{ "project": "my-project", "location": "us-central1", "models": ["gemini-2.0-flash"], "credentialOrigins": ["https://oauth2.googleapis.com"] }
```

None is listed by default. An origin missing from the gate's list fails with `sharing/origin-not-allowed` before any request, and a `token_uri` the route does not name fails with `egress/not-permitted`.

Only one token refresh runs at a time. Each credential request is bounded by the chain's timeout of 30 s, so an attempt that stops waiting leaves at most one refresh running.

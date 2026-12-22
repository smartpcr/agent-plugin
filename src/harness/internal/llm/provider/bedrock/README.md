# bedrock

Amazon Bedrock route (DH-D-LLM-7), built only under the `dsh_bedrock` tag as the `llm.bedrock` component. Requests are signed with SigV4 from the AWS standard credential chain already on the machine. The harness starts no sign-in flow.

## Credential origins (P-60)

Every request the AWS chain sends goes through an egress client. Each client holds a `model-request` permit that the sharing gate gave for one origin. Two settings must both name the origin:

- the route's `credentialOrigins`, which lists the origins its chain reaches;
- the gate's `sharing.kinds.model-request.origins`, which opts each one in.

| Chain source | Origin to list |
| --- | --- |
| Web identity or `AssumeRole` | `https://sts.<region>.amazonaws.com`, or the `AWS_ENDPOINT_URL_STS` origin |
| Container credentials | the `AWS_CONTAINER_CREDENTIALS_FULL_URI` origin, or `http://169.254.170.2` |
| EC2 instance metadata | `http://169.254.169.254` |
| Static keys, or a profile holding keys | none |

The gate's setting, `sharing.kinds.model-request`:

```json
{ "enabled": true, "endpoint": "https://bedrock-runtime.us-east-1.amazonaws.com", "origins": ["https://sts.us-east-1.amazonaws.com"] }
```

The `llm.bedrock` component's configuration:

```json
{ "region": "us-east-1", "models": ["anthropic.claude-3-5-sonnet-20241022-v2:0"], "credentialOrigins": ["https://sts.us-east-1.amazonaws.com"] }
```

None is listed by default. The attempt fails with the gate's `sharing/origin-not-allowed` before any request when a route origin is not listed with the gate. A chain request to an origin the route does not name fails with `egress/not-permitted` before it is sent. An empty chain fails with `llm/missing-credential`.
